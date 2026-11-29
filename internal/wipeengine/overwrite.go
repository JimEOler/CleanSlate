package wipeengine

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"cleanslate/internal/discovery"
)

type passTemplate struct {
	name    string
	pattern string
	fill    byte
	random  bool
}

type throughputSample struct {
	at    time.Time
	bytes uint64
}

type overwriteTracker struct {
	method         WipeMethod
	sizeBytes      uint64
	startedAt      time.Time
	interval       time.Duration
	lastEmitAt     time.Time
	samples        []throughputSample
	passes         []PassStatus
	onProgress     func(WipeProgress)
	nowFn          func() time.Time
	totalWorkBytes uint64
}

// RunOverwrite executes a fail-closed, chunk-by-chunk unbuffered HDD overwrite
// with per-chunk flush and full byte-for-byte read-back verification.
func RunOverwrite(
	ctx context.Context,
	drive discovery.DriveInfo,
	disk RawDisk,
	method WipeMethod,
	opts OverwriteOptions,
	onProgress func(WipeProgress),
) WipeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	startedAt := nowFn()

	templates, chunkSize, sizeBytes, sectorBytes, err := validateOverwriteInputs(drive, disk, method, opts.ChunkSize)
	if err != nil {
		return preValidationFailedResult(method, startedAt, nowFn(), err)
	}

	allocator := opts.Allocator
	if allocator == nil {
		allocator = newDefaultBufferAllocator()
	}
	randReader := opts.RandReader
	if randReader == nil {
		randReader = rand.Reader
	}
	interval := opts.ProgressInterval
	if interval <= 0 {
		interval = DefaultProgressInterval
	}

	passes := make([]PassStatus, len(templates))
	for i, tpl := range templates {
		passes[i] = PassStatus{
			Index:   i + 1,
			Name:    tpl.name,
			Pattern: tpl.pattern,
			State:   "pending",
		}
	}

	writeBuf, releaseWrite, err := allocator.Alloc(chunkSize)
	if err != nil {
		return preValidationFailedResult(method, startedAt, nowFn(), fmt.Errorf("allocate write buffer: %w", err))
	}
	defer func() {
		if releaseWrite != nil {
			releaseWrite()
		}
	}()
	if len(writeBuf) < chunkSize {
		return preValidationFailedResult(method, startedAt, nowFn(), fmt.Errorf("write buffer length %d < chunk size %d", len(writeBuf), chunkSize))
	}
	writeBuf = writeBuf[:chunkSize]

	skipVerify := method == MethodFast
	var verifyBuf []byte
	if !skipVerify {
		var releaseVerify func()
		verifyBuf, releaseVerify, err = allocator.Alloc(chunkSize)
		if err != nil {
			return preValidationFailedResult(method, startedAt, nowFn(), fmt.Errorf("allocate verify buffer: %w", err))
		}
		defer func() {
			if releaseVerify != nil {
				releaseVerify()
			}
		}()
		if len(verifyBuf) < chunkSize {
			return preValidationFailedResult(method, startedAt, nowFn(), fmt.Errorf("verify buffer length %d < chunk size %d", len(verifyBuf), chunkSize))
		}
		verifyBuf = verifyBuf[:chunkSize]
	}

	tracker := &overwriteTracker{
		method:         method,
		sizeBytes:      sizeBytes,
		startedAt:      startedAt,
		interval:       interval,
		samples:        []throughputSample{{at: startedAt, bytes: 0}},
		passes:         passes,
		onProgress:     onProgress,
		nowFn:          nowFn,
		totalWorkBytes: uint64(len(templates)) * sizeBytes,
	}

	verificationScope := formatOverwriteVerificationScope(method, drive.Identity.Media, sizeBytes, sectorBytes)
	var lastVerifiedOffset uint64

	for passIdx, tpl := range templates {
		lastVerifiedOffset = 0
		if ctxErr := ctx.Err(); ctxErr != nil {
			return tracker.finishInconclusive(passIdx, lastVerifiedOffset, verificationScope, fmt.Sprintf("Wipe cancelled: %v", ctxErr), false)
		}

		passStart := nowFn()
		passes[passIdx].State = "writing"
		tracker.emit(passIdx, 0, true, fmt.Sprintf("%s (%s): starting...", tpl.name, tpl.pattern), true)

		if !tpl.random {
			fillBytes(writeBuf, tpl.fill)
		}

		var offset uint64
		var chunkIdx uint64
		for offset < sizeBytes {
			if ctxErr := ctx.Err(); ctxErr != nil {
				passes[passIdx].Duration = nonNegativeDuration(nowFn().Sub(passStart))
				passes[passIdx].State = "inconclusive"
				return tracker.finishInconclusive(passIdx, lastVerifiedOffset, verificationScope, fmt.Sprintf("Wipe cancelled: %v", ctxErr), false)
			}

			chunkLen := uint64(chunkSize)
			if remaining := sizeBytes - offset; remaining < chunkLen {
				chunkLen = remaining
			}
			wSlice := writeBuf[:chunkLen]

			if tpl.random {
				if _, err := io.ReadFull(randReader, wSlice); err != nil {
					return tracker.abortChunkIO(passIdx, passStart, offset, chunkIdx, sectorBytes, lastVerifiedOffset, verificationScope, false, fmt.Sprintf("CSPRNG read failure at offset %d: %v", offset, err), nil)
				}
			}

			nWritten, writeErr := disk.WriteAt(wSlice, int64(offset))
			if writeErr != nil {
				return tracker.abortChunkIO(passIdx, passStart, offset, chunkIdx, sectorBytes, lastVerifiedOffset, verificationScope, true, fmt.Sprintf("write error at offset %d: %v", offset, writeErr), writeErr)
			}
			if nWritten != int(chunkLen) {
				return tracker.abortChunkIO(passIdx, passStart, offset, chunkIdx, sectorBytes, lastVerifiedOffset, verificationScope, false, fmt.Sprintf("short write at offset %d: wrote %d of %d bytes", offset, nWritten, chunkLen), nil)
			}
			passes[passIdx].BytesWritten += chunkLen

			if skipVerify {
				offset += chunkLen
				chunkIdx++
				tracker.recordSample(passIdx, offset)
				tracker.emit(passIdx, offset, false, fmt.Sprintf("%s (%s): %s / %s written", tpl.name, tpl.pattern, formatUintComma(offset), formatUintComma(sizeBytes)), true)
				continue
			}

			if flushErr := disk.Flush(); flushErr != nil {
				return tracker.abortChunkIO(passIdx, passStart, offset, chunkIdx, sectorBytes, lastVerifiedOffset, verificationScope, true, fmt.Sprintf("flush error at offset %d: %v", offset, flushErr), flushErr)
			}

			vSlice := verifyBuf[:chunkLen]
			passes[passIdx].State = "verifying"
			nRead, readErr := disk.ReadAt(vSlice, int64(offset))
			if readErr != nil {
				return tracker.abortChunkIO(passIdx, passStart, offset, chunkIdx, sectorBytes, lastVerifiedOffset, verificationScope, true, fmt.Sprintf("read-back error at offset %d: %v", offset, readErr), readErr)
			}
			if nRead != int(chunkLen) {
				return tracker.abortChunkIO(passIdx, passStart, offset, chunkIdx, sectorBytes, lastVerifiedOffset, verificationScope, false, fmt.Sprintf("short read-back at offset %d: read %d of %d bytes", offset, nRead, chunkLen), nil)
			}

			if !bytes.Equal(wSlice, vSlice) {
				firstRel, mismatchCount := diffChunkBytes(wSlice, vSlice)
				failOff := offset + uint64(firstRel)
				failLBA := failOff / uint64(sectorBytes)
				chunkCopy := chunkIdx
				passes[passIdx].Mismatches += mismatchCount
				passes[passIdx].Duration = nonNegativeDuration(nowFn().Sub(passStart))
				passes[passIdx].State = "failed"
				msg := fmt.Sprintf("read-back mismatch at byte offset %d (LBA %d, chunk %d): wrote 0x%02X, read 0x%02X",
					failOff, failLBA, chunkCopy, wSlice[firstRel], vSlice[firstRel])
				return tracker.finishFailed(passIdx, lastVerifiedOffset, verificationScope, mismatchCount, &failOff, &failLBA, &chunkCopy, msg)
			}

			offset += chunkLen
			chunkIdx++
			passes[passIdx].BytesVerified = offset
			lastVerifiedOffset = offset
			passes[passIdx].State = "writing"
			tracker.recordSample(passIdx, offset)
			tracker.emit(passIdx, offset, false, fmt.Sprintf("%s (%s): %s / %s verified", tpl.name, tpl.pattern, formatUintComma(offset), formatUintComma(sizeBytes)), true)
		}

		if skipVerify {
			if flushErr := disk.Flush(); flushErr != nil {
				return tracker.abortChunkIO(passIdx, passStart, sizeBytes, chunkIdx, sectorBytes, lastVerifiedOffset, verificationScope, true, fmt.Sprintf("end-of-pass flush error: %v", flushErr), flushErr)
			}
		}

		passes[passIdx].Duration = nonNegativeDuration(nowFn().Sub(passStart))
		passes[passIdx].State = "completed"
		tracker.emit(passIdx, sizeBytes, true, fmt.Sprintf("%s (%s): completed", tpl.name, tpl.pattern), true)
	}

	endedAt := nowFn()
	if skipVerify {
		tracker.emit(len(passes)-1, sizeBytes, true, "Fast wipe completed (no read-back verification)", false)
		return WipeResult{
			Method:             method,
			Outcome:            OutcomeCompleted,
			Headline:           "Fast wipe completed",
			Summary:            fmt.Sprintf("One pass of 0x00 wrote and flushed %s bytes across the host-addressable area. No read-back verification was performed.", formatUintComma(sizeBytes)),
			StartedAt:          startedAt,
			EndedAt:            endedAt,
			Passes:             clonePasses(passes),
			Mismatches:         0,
			LastVerifiedOffset: 0,
			ProgressPercent:    100,
			VerificationScope:  verificationScope,
		}
	}

	tracker.emit(len(passes)-1, sizeBytes, true, "Overwrite and read-back verification completed", false)

	return WipeResult{
		Method:             method,
		Outcome:            OutcomeCompleted,
		Headline:           "Overwrite completed and verified",
		Summary:            fmt.Sprintf("All %d pass(es) wrote and read-back verified %s bytes.", len(passes), formatUintComma(sizeBytes)),
		StartedAt:          startedAt,
		EndedAt:            endedAt,
		Passes:             clonePasses(passes),
		Mismatches:         0,
		LastVerifiedOffset: sizeBytes,
		ProgressPercent:    100,
		VerificationScope:  verificationScope,
	}
}

func validateOverwriteInputs(
	drive discovery.DriveInfo,
	disk RawDisk,
	method WipeMethod,
	requestedChunk int,
) ([]passTemplate, int, uint64, uint32, error) {
	if disk == nil {
		return nil, 0, 0, 0, errors.New("raw disk handle must not be nil")
	}

	var templates []passTemplate
	switch method {
	case MethodFast, MethodLevel1:
		templates = []passTemplate{
			{name: "Pass 1", pattern: "0x00", fill: 0x00},
		}
	case MethodLevel2:
		templates = []passTemplate{
			{name: "Pass 1", pattern: "0x00", fill: 0x00},
			{name: "Pass 2", pattern: "0xFF", fill: 0xFF},
			{name: "Pass 3", pattern: "crypto/rand", random: true},
		}
	default:
		return nil, 0, 0, 0, fmt.Errorf("invalid overwrite method %q", method)
	}

	if drive.Identity.Media != discovery.MediaHDD && drive.Identity.Media != discovery.MediaRemovableFlash {
		return nil, 0, 0, 0, fmt.Errorf("overwrite is only permitted for positively identified HDD or removable USB flash media (got %q)", drive.Identity.Media)
	}
	if drive.Eligibility != discovery.EligibleOverwrite {
		return nil, 0, 0, 0, fmt.Errorf("drive eligibility %q does not permit overwrite", drive.Eligibility)
	}

	sizeBytes := disk.SizeBytes()
	sectorBytes := disk.LogicalSectorBytes()
	if sizeBytes == 0 {
		return nil, 0, sizeBytes, sectorBytes, errors.New("drive capacity must be > 0 bytes")
	}
	if sectorBytes == 0 {
		return nil, 0, sizeBytes, sectorBytes, errors.New("logical sector size must be > 0 bytes")
	}
	if sizeBytes%uint64(sectorBytes) != 0 {
		return nil, 0, sizeBytes, sectorBytes, fmt.Errorf("drive capacity %d is not a multiple of logical sector size %d", sizeBytes, sectorBytes)
	}
	if sizeBytes > math.MaxInt64 {
		return nil, 0, sizeBytes, sectorBytes, fmt.Errorf("drive capacity %d exceeds int64 addressable offset", sizeBytes)
	}
	if drive.Identity.CapacityBytes != 0 && drive.Identity.CapacityBytes != sizeBytes {
		return nil, 0, sizeBytes, sectorBytes, fmt.Errorf("opened disk capacity %d does not match drive identity capacity %d", sizeBytes, drive.Identity.CapacityBytes)
	}
	if drive.LogicalSectorBytes != 0 && drive.LogicalSectorBytes != sectorBytes {
		return nil, 0, sizeBytes, sectorBytes, fmt.Errorf("opened disk sector size %d does not match drive sector size %d", sectorBytes, drive.LogicalSectorBytes)
	}

	chunkSize := requestedChunk
	if chunkSize <= 0 {
		if method == MethodFast {
			chunkSize = DefaultFastChunkSize
		} else {
			chunkSize = DefaultChunkSize
		}
		if uint64(chunkSize) > uint64(sectorBytes) {
			chunkSize = (chunkSize / int(sectorBytes)) * int(sectorBytes)
		}
		if chunkSize == 0 {
			chunkSize = int(sectorBytes)
		}
	} else if chunkSize < int(sectorBytes) || chunkSize%int(sectorBytes) != 0 {
		return nil, 0, sizeBytes, sectorBytes, fmt.Errorf("chunk size %d is not a positive multiple of logical sector size %d", chunkSize, sectorBytes)
	}

	return templates, chunkSize, sizeBytes, sectorBytes, nil
}

func preValidationFailedResult(
	method WipeMethod,
	startedAt time.Time,
	endedAt time.Time,
	err error,
) WipeResult {
	return WipeResult{
		Method:            method,
		Outcome:           OutcomeFailed,
		Headline:          "Overwrite aborted before writing",
		Summary:           err.Error(),
		StartedAt:         startedAt,
		EndedAt:           endedAt,
		ErrMessage:        err.Error(),
		VerificationScope: "No host-addressable LBAs verified (pre-flight validation failed).",
	}
}

func (t *overwriteTracker) recordSample(passIdx int, currentPassVerified uint64) {
	now := t.nowFn()
	totalDone := uint64(passIdx)*t.sizeBytes + currentPassVerified
	t.samples = append(t.samples, throughputSample{at: now, bytes: totalDone})

	cutoff := now.Add(-throughputWindow)
	trim := 0
	for len(t.samples)-trim > 2 && t.samples[trim+1].at.Before(cutoff) {
		trim++
	}
	if trim > 0 {
		t.samples = append([]throughputSample(nil), t.samples[trim:]...)
	}
}

func (t *overwriteTracker) throughputAndRemaining(now time.Time, passIdx int, offsetInPass uint64) (float64, time.Duration) {
	currentTotal := uint64(passIdx)*t.sizeBytes + offsetInPass
	if currentTotal == 0 {
		return 0, 0
	}

	var bps float64
	if len(t.samples) >= 2 {
		first := t.samples[0]
		last := t.samples[len(t.samples)-1]
		if dt := last.at.Sub(first.at); dt > 0 && last.bytes >= first.bytes {
			bps = float64(last.bytes-first.bytes) / dt.Seconds()
		}
	}
	if bps <= 0 {
		if elapsed := now.Sub(t.startedAt); elapsed > 0 {
			bps = float64(currentTotal) / elapsed.Seconds()
		}
	}
	if bps <= 0 || currentTotal >= t.totalWorkBytes {
		return bps, 0
	}
	remBytes := t.totalWorkBytes - currentTotal
	return bps, time.Duration(float64(remBytes) / bps * float64(time.Second))
}

func (t *overwriteTracker) overallPercent(passIdx int, offsetInPass uint64) float64 {
	if t.totalWorkBytes == 0 {
		return 0
	}
	done := uint64(passIdx)*t.sizeBytes + offsetInPass
	pct := float64(done) / float64(t.totalWorkBytes) * 100.0
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

func (t *overwriteTracker) emit(passIdx int, offsetInPass uint64, force bool, statusText string, cancelAllowed bool) {
	if t.onProgress == nil {
		return
	}
	now := t.nowFn()
	if !force && !t.lastEmitAt.IsZero() && now.Sub(t.lastEmitAt) < t.interval {
		return
	}
	t.lastEmitAt = now

	var passPct float64
	if t.sizeBytes > 0 {
		passPct = float64(offsetInPass) / float64(t.sizeBytes) * 100.0
	}
	bps, remaining := t.throughputAndRemaining(now, passIdx, offsetInPass)
	t.onProgress(WipeProgress{
		Method:         t.method,
		CurrentPass:    passIdx + 1,
		TotalPasses:    len(t.passes),
		OverallPercent: t.overallPercent(passIdx, offsetInPass),
		PassPercent:    passPct,
		Passes:         clonePasses(t.passes),
		Elapsed:        nonNegativeDuration(now.Sub(t.startedAt)),
		Remaining:      remaining,
		ThroughputBps:  bps,
		CurrentOffset:  offsetInPass,
		TotalBytes:     t.sizeBytes,
		CancelAllowed:  cancelAllowed,
		StatusText:     statusText,
	})
}

func (t *overwriteTracker) abortChunkIO(
	passIdx int,
	passStart time.Time,
	offset uint64,
	chunkIdx uint64,
	sectorBytes uint32,
	lastVerifiedOffset uint64,
	verificationScope string,
	allowDisconnect bool,
	errMsg string,
	cause error,
) WipeResult {
	t.passes[passIdx].Duration = nonNegativeDuration(t.nowFn().Sub(passStart))
	if allowDisconnect && isDisconnectError(cause) {
		t.passes[passIdx].State = "inconclusive"
		return t.finishInconclusive(passIdx, lastVerifiedOffset, verificationScope, cause.Error(), true)
	}
	t.passes[passIdx].State = "failed"
	offCopy, lbaCopy, chunkCopy := offset, offset/uint64(sectorBytes), chunkIdx
	return t.finishFailed(passIdx, lastVerifiedOffset, verificationScope, 0, &offCopy, &lbaCopy, &chunkCopy, errMsg)
}

func (t *overwriteTracker) progressOffsetFor(passIdx int, lastVerifiedOffset uint64) uint64 {
	if t.method == MethodFast && passIdx >= 0 && passIdx < len(t.passes) {
		return t.passes[passIdx].BytesWritten
	}
	return lastVerifiedOffset
}

func (t *overwriteTracker) finishFailed(
	passIdx int,
	lastVerifiedOffset uint64,
	verificationScope string,
	mismatches uint64,
	failedOffset *uint64,
	failedLBA *uint64,
	failedChunk *uint64,
	errMsg string,
) WipeResult {
	endedAt := t.nowFn()
	progOffset := t.progressOffsetFor(passIdx, lastVerifiedOffset)
	pct := t.overallPercent(passIdx, progOffset)
	t.emit(passIdx, progOffset, true, "Failed: "+errMsg, false)

	headline := "Overwrite failed"
	if mismatches > 0 {
		headline = "Read-back verification mismatch detected"
	} else if t.method == MethodFast {
		headline = "Fast wipe failed"
	}
	return WipeResult{
		Method:             t.method,
		Outcome:            OutcomeFailed,
		Headline:           headline,
		Summary:            errMsg,
		StartedAt:          t.startedAt,
		EndedAt:            endedAt,
		Passes:             clonePasses(t.passes),
		Mismatches:         mismatches,
		FailedOffset:       failedOffset,
		FailedLBA:          failedLBA,
		FailedChunk:        failedChunk,
		LastVerifiedOffset: lastVerifiedOffset,
		ProgressPercent:    pct,
		ErrMessage:         errMsg,
		VerificationScope:  verificationScope,
	}
}

func (t *overwriteTracker) finishInconclusive(
	passIdx int,
	lastVerifiedOffset uint64,
	verificationScope string,
	reason string,
	disconnected bool,
) WipeResult {
	endedAt := t.nowFn()
	progOffset := t.progressOffsetFor(passIdx, lastVerifiedOffset)
	pct := t.overallPercent(passIdx, progOffset)
	t.emit(passIdx, progOffset, true, "Inconclusive: "+reason, false)

	headline := "Wipe cancelled — outcome inconclusive"
	if disconnected {
		headline = "Drive disconnected — outcome inconclusive"
	}
	summary := fmt.Sprintf("Stopped with %s bytes verified in the active pass: %s", formatUintComma(lastVerifiedOffset), reason)
	if t.method == MethodFast {
		summary = fmt.Sprintf("Stopped with %s bytes written in the active pass (read-back skipped): %s", formatUintComma(progOffset), reason)
	}
	return WipeResult{
		Method:             t.method,
		Outcome:            OutcomeInconclusive,
		Headline:           headline,
		Summary:            summary,
		StartedAt:          t.startedAt,
		EndedAt:            endedAt,
		Passes:             clonePasses(t.passes),
		LastVerifiedOffset: lastVerifiedOffset,
		ProgressPercent:    pct,
		ErrMessage:         reason,
		VerificationScope:  verificationScope,
	}
}

func fillBytes(buf []byte, val byte) {
	if len(buf) == 0 {
		return
	}
	buf[0] = val
	for bp := 1; bp < len(buf); bp *= 2 {
		copy(buf[bp:], buf[:bp])
	}
}

func diffChunkBytes(expected []byte, actual []byte) (firstIdx int, count uint64) {
	firstIdx = -1
	for i := range expected {
		if expected[i] != actual[i] {
			if firstIdx < 0 {
				firstIdx = i
			}
			count++
		}
	}
	return firstIdx, count
}

func clonePasses(src []PassStatus) []PassStatus {
	if len(src) == 0 {
		return nil
	}
	out := make([]PassStatus, len(src))
	copy(out, src)
	return out
}

func nonNegativeDuration(d time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	return d
}

func formatOverwriteVerificationScope(method WipeMethod, media discovery.MediaType, sizeBytes uint64, sectorBytes uint32) string {
	totalSectors := sizeBytes / uint64(sectorBytes)
	maxLBA := uint64(0)
	if totalSectors > 0 {
		maxLBA = totalSectors - 1
	}
	if method == MethodFast {
		if media == discovery.MediaRemovableFlash {
			return fmt.Sprintf(
				"No read-back verification was performed. One pass of 0x00 was written and flushed across the host-addressable area, LBA 0 to %s. Removable flash wear leveling, spare blocks, and remapped areas are not accessible to host overwrite.",
				formatUintComma(maxLBA),
			)
		}
		return fmt.Sprintf(
			"No read-back verification was performed. One pass of 0x00 was written and flushed across the host-addressable area, LBA 0 to %s. Remapped sectors and host-protected areas are not accessible to the tool.",
			formatUintComma(maxLBA),
		)
	}
	if media == discovery.MediaRemovableFlash {
		return fmt.Sprintf(
			"Host-addressable area, LBA 0 to %s. Removable flash wear leveling, spare blocks, and remapped areas are not accessible to host overwrite and were not verified.",
			formatUintComma(maxLBA),
		)
	}
	return fmt.Sprintf(
		"Host-addressable area, LBA 0 to %s. Remapped sectors and host-protected areas are not accessible to the tool and were not verified.",
		formatUintComma(maxLBA),
	)
}

func formatUintComma(v uint64) string {
	s := strconv.FormatUint(v, 10)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + (len(s)-1)/3)
	rem := len(s) % 3
	if rem == 0 {
		rem = 3
	}
	b.WriteString(s[:rem])
	for i := rem; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func isDisconnectError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, ErrDeviceDisconnected) || isPlatformDisconnectError(err)
}

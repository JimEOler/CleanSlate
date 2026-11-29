package wipeengine

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
	"unsafe"

	"cleanslate/internal/discovery"

	"golang.org/x/sys/windows"
)

type writeRecord struct {
	pass   int
	offset int64
	length int
}

type reinitCall struct {
	method                   discovery.SanitizeMethod
	timeoutSec               uint32
	disallowUnrestrictedExit bool
}

type fakeRawDisk struct {
	data          []byte
	sectorBytes   uint32
	writeCalls    []writeRecord
	readCalls     int
	flushCalls    int
	reinitCalls   []reinitCall
	closeCalls    int
	passSnapshots [][]byte

	onWrite       func(callIdx int, p []byte, off int64) (int, error, bool)
	onRead        func(callIdx int, p []byte, off int64) (int, error, bool)
	onFlush       func(callIdx int) error
	onReinit      func(method discovery.SanitizeMethod, timeoutSec uint32, disallowUnrestrictedExit bool) error
	flipReadByte  func(readCallIdx int, off int64, buf []byte)
	currentPassID int
}

func newFakeRawDisk(size uint64, sector uint32, fill byte) *fakeRawDisk {
	data := make([]byte, size)
	for i := range data {
		data[i] = fill
	}
	return &fakeRawDisk{
		data:        data,
		sectorBytes: sector,
	}
}

func (d *fakeRawDisk) SizeBytes() uint64          { return uint64(len(d.data)) }
func (d *fakeRawDisk) LogicalSectorBytes() uint32 { return d.sectorBytes }

func (d *fakeRawDisk) WriteAt(p []byte, off int64) (int, error) {
	idx := len(d.writeCalls)
	d.writeCalls = append(d.writeCalls, writeRecord{
		pass:   d.currentPassID,
		offset: off,
		length: len(p),
	})
	if d.onWrite != nil {
		if n, err, handled := d.onWrite(idx, p, off); handled {
			return n, err
		}
	}
	if off < 0 || off+int64(len(p)) > int64(len(d.data)) {
		return 0, fmt.Errorf("write out of bounds: off=%d len=%d size=%d", off, len(p), len(d.data))
	}
	copy(d.data[off:off+int64(len(p))], p)
	return len(p), nil
}

func (d *fakeRawDisk) ReadAt(p []byte, off int64) (int, error) {
	idx := d.readCalls
	d.readCalls++
	if d.onRead != nil {
		if n, err, handled := d.onRead(idx, p, off); handled {
			return n, err
		}
	}
	if off < 0 || off+int64(len(p)) > int64(len(d.data)) {
		return 0, fmt.Errorf("read out of bounds: off=%d len=%d size=%d", off, len(p), len(d.data))
	}
	copy(p, d.data[off:off+int64(len(p))])
	if d.flipReadByte != nil {
		d.flipReadByte(idx, off, p)
	}
	return len(p), nil
}

func (d *fakeRawDisk) Flush() error {
	idx := d.flushCalls
	d.flushCalls++
	if d.onFlush != nil {
		return d.onFlush(idx)
	}
	return nil
}

func (d *fakeRawDisk) ReinitializeMedia(method discovery.SanitizeMethod, timeoutSec uint32, disallowUnrestrictedExit bool) error {
	d.reinitCalls = append(d.reinitCalls, reinitCall{
		method:                   method,
		timeoutSec:               timeoutSec,
		disallowUnrestrictedExit: disallowUnrestrictedExit,
	})
	if d.onReinit != nil {
		return d.onReinit(method, timeoutSec, disallowUnrestrictedExit)
	}
	return nil
}

func (d *fakeRawDisk) Close() error {
	d.closeCalls++
	return nil
}

type trackingAllocator struct {
	allocCalls   int
	releaseCalls int
	sizes        []int
}

func (a *trackingAllocator) Alloc(size int) ([]byte, func(), error) {
	a.allocCalls++
	a.sizes = append(a.sizes, size)
	buf := make([]byte, size)
	released := false
	return buf, func() {
		if !released {
			released = true
			a.releaseCalls++
		}
	}, nil
}

type failingAllocator struct {
	err error
}

func (a failingAllocator) Alloc(_ int) ([]byte, func(), error) {
	return nil, nil, a.err
}

type deterministicRandReader struct {
	offset uint64
}

func (r *deterministicRandReader) Read(p []byte) (int, error) {
	for i := range p {
		x := r.offset + uint64(i)
		p[i] = byte((x*37 + (x>>8)*13 + 11) & 0xFF)
	}
	r.offset += uint64(len(p))
	return len(p), nil
}

type failingRandReader struct {
	err error
}

func (r failingRandReader) Read(_ []byte) (int, error) {
	return 0, r.err
}

func sampleHDDDrive(capacity uint64, sector uint32) discovery.DriveInfo {
	return discovery.DriveInfo{
		DiskNumber: 1,
		DevicePath: `\\.\PHYSICALDRIVE1`,
		Identity: discovery.StableIdentity{
			Serial:        "WD-TEST-1234",
			Model:         "WDC WD2003FZEX",
			CapacityBytes: capacity,
			Bus:           discovery.BusSATA,
			Media:         discovery.MediaHDD,
		},
		LogicalSectorBytes:  sector,
		PhysicalSectorBytes: 4096,
		Eligibility:         discovery.EligibleOverwrite,
		StatusLabel:         "Eligible · overwrite",
	}
}

func sampleNVMeDrive(method discovery.SanitizeMethod) discovery.DriveInfo {
	return discovery.DriveInfo{
		DiskNumber: 2,
		DevicePath: `\\.\PHYSICALDRIVE2`,
		Identity: discovery.StableIdentity{
			Serial:        "NVME-TEST-9999",
			Model:         "Samsung SSD 990 PRO",
			CapacityBytes: 1000204886016,
			Bus:           discovery.BusNVMe,
			Media:         discovery.MediaNVMe,
		},
		LogicalSectorBytes:      512,
		PhysicalSectorBytes:     4096,
		NativeSanitizeSupported: true,
		NativeSanitizeMethod:    method,
		Eligibility:             discovery.EligibleNativeSanitize,
		StatusLabel:             "Eligible · native sanitize",
	}
}

func sampleSATASSDDrive() discovery.DriveInfo {
	return discovery.DriveInfo{
		DiskNumber: 3,
		DevicePath: `\\.\PHYSICALDRIVE3`,
		Identity: discovery.StableIdentity{
			Serial:        "SATA-SSD-5555",
			Model:         "Crucial MX500",
			CapacityBytes: 500107862016,
			Bus:           discovery.BusSATA,
			Media:         discovery.MediaSSD,
		},
		LogicalSectorBytes:      512,
		PhysicalSectorBytes:     4096,
		NativeSanitizeSupported: true,
		NativeSanitizeMethod:    discovery.SanitizeSATADefault,
		Eligibility:             discovery.EligibleNativeSanitize,
		StatusLabel:             "Eligible · native sanitize",
	}
}

func sampleRemovableFlashDrive(capacity uint64, sector uint32) discovery.DriveInfo {
	return discovery.DriveInfo{
		DiskNumber: 1,
		DevicePath: `\\.\PHYSICALDRIVE1`,
		Identity: discovery.StableIdentity{
			Serial:        "047902743090",
			UniqueID:      `USBSTOR\DISK&VEN_&PROD_&REV_PMAP\0707395F1B7F4924&0:YellowBox`,
			Model:         "Generic Physical Disk",
			CapacityBytes: capacity,
			Bus:           discovery.BusUSB,
			Media:         discovery.MediaRemovableFlash,
		},
		LogicalSectorBytes:  sector,
		PhysicalSectorBytes: sector,
		IsUSB:               true,
		IsRemovable:         true,
		Eligibility:         discovery.EligibleOverwrite,
		StatusLabel:         "Eligible · overwrite (USB flash)",
	}
}

func TestRunOverwrite_Level1FullZeroWriteFlushAndReadBack(t *testing.T) {
	const sizeBytes uint64 = 2621440 // 2.5 MiB (5120 * 512B; non-1 MiB multiple)
	const sector uint32 = 512

	disk := newFakeRawDisk(sizeBytes, sector, 0xAA)
	drive := sampleHDDDrive(sizeBytes, sector)
	alloc := &trackingAllocator{}

	clockTime := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	opts := OverwriteOptions{
		Allocator:        alloc,
		ProgressInterval: 10 * time.Millisecond,
		Now: func() time.Time {
			clockTime = clockTime.Add(500 * time.Millisecond)
			return clockTime
		},
	}

	var progressUpdates []WipeProgress
	res := RunOverwrite(context.Background(), drive, disk, MethodLevel1, opts, func(p WipeProgress) {
		progressUpdates = append(progressUpdates, p)
	})

	if res.Outcome != OutcomeCompleted {
		t.Fatalf("Outcome = %q, want %q (err=%q)", res.Outcome, OutcomeCompleted, res.ErrMessage)
	}
	if res.Method != MethodLevel1 {
		t.Fatalf("Method = %q, want %q", res.Method, MethodLevel1)
	}
	if len(disk.writeCalls) != 3 {
		t.Fatalf("writeCalls = %d, want 3 (1 MiB, 1 MiB, 0.5 MiB); got %+v", len(disk.writeCalls), disk.writeCalls)
	}
	wantSizes := []int{1048576, 1048576, 524288}
	wantOffsets := []int64{0, 1048576, 2097152}
	for i := range wantSizes {
		if disk.writeCalls[i].length != wantSizes[i] || disk.writeCalls[i].offset != wantOffsets[i] {
			t.Fatalf("chunk %d = (off=%d, len=%d), want (off=%d, len=%d)",
				i, disk.writeCalls[i].offset, disk.writeCalls[i].length, wantOffsets[i], wantSizes[i])
		}
	}
	if disk.flushCalls < 3 {
		t.Fatalf("flushCalls = %d, want >= 3", disk.flushCalls)
	}
	if disk.readCalls != 3 {
		t.Fatalf("readCalls = %d, want 3", disk.readCalls)
	}
	for i, b := range disk.data {
		if b != 0x00 {
			t.Fatalf("disk byte[%d] = 0x%02X, want 0x00", i, b)
		}
	}
	if len(res.Passes) != 1 {
		t.Fatalf("len(Passes) = %d, want 1", len(res.Passes))
	}
	p := res.Passes[0]
	if p.Pattern != "0x00" || p.State != "completed" || p.BytesWritten != sizeBytes || p.BytesVerified != sizeBytes || p.Mismatches != 0 {
		t.Fatalf("PassStatus[0] = %+v, unexpected fields", p)
	}
	if res.LastVerifiedOffset != sizeBytes {
		t.Fatalf("LastVerifiedOffset = %d, want %d", res.LastVerifiedOffset, sizeBytes)
	}
	if res.Mismatches != 0 || res.FailedOffset != nil || res.FailedLBA != nil || res.FailedChunk != nil {
		t.Fatalf("expected zero failures, got mismatches=%d off=%v lba=%v chunk=%v",
			res.Mismatches, res.FailedOffset, res.FailedLBA, res.FailedChunk)
	}
	if !strings.Contains(res.VerificationScope, "0 to 5,119") {
		t.Fatalf("VerificationScope = %q, want LBA range 0 to 5,119", res.VerificationScope)
	}
	if alloc.allocCalls != 2 || alloc.releaseCalls != 2 {
		t.Fatalf("allocator alloc=%d release=%d, want 2/2", alloc.allocCalls, alloc.releaseCalls)
	}
	if len(progressUpdates) == 0 {
		t.Fatalf("expected at least one progress update")
	}
	if last := progressUpdates[len(progressUpdates)-1]; last.OverallPercent != 100 {
		t.Fatalf("final progress OverallPercent = %v, want 100", last.OverallPercent)
	}
}

func TestRunOverwrite_Level2ThreePassesWithCryptoRandVerification(t *testing.T) {
	const sizeBytes uint64 = 1572864 // 1.5 MiB (1 MiB + 0.5 MiB)
	const sector uint32 = 512

	disk := newFakeRawDisk(sizeBytes, sector, 0x55)
	drive := sampleHDDDrive(sizeBytes, sector)
	alloc := &trackingAllocator{}

	var pass1SeenZero = true
	var pass2SeenFF = true
	disk.onWrite = func(callIdx int, p []byte, off int64) (int, error, bool) {
		// Chunks 0..1 = Pass 1, Chunks 2..3 = Pass 2, Chunks 4..5 = Pass 3
		switch callIdx / 2 {
		case 0:
			for _, b := range p {
				if b != 0x00 {
					pass1SeenZero = false
					break
				}
			}
		case 1:
			for _, b := range p {
				if b != 0xFF {
					pass2SeenFF = false
					break
				}
			}
		}
		return 0, nil, false
	}

	opts := OverwriteOptions{
		Allocator:  alloc,
		RandReader: &deterministicRandReader{},
	}

	res := RunOverwrite(context.Background(), drive, disk, MethodLevel2, opts, nil)

	if res.Outcome != OutcomeCompleted {
		t.Fatalf("Outcome = %q, want %q (err=%q)", res.Outcome, OutcomeCompleted, res.ErrMessage)
	}
	if res.Method != MethodLevel2 {
		t.Fatalf("Method = %q, want %q", res.Method, MethodLevel2)
	}
	if !pass1SeenZero {
		t.Fatalf("Pass 1 wrote non-0x00 bytes")
	}
	if !pass2SeenFF {
		t.Fatalf("Pass 2 wrote non-0xFF bytes")
	}
	if len(disk.writeCalls) != 6 || disk.readCalls != 6 || disk.flushCalls < 6 {
		t.Fatalf("unexpected I/O counts: writes=%d reads=%d flushes=%d",
			len(disk.writeCalls), disk.readCalls, disk.flushCalls)
	}

	expectedRand := make([]byte, sizeBytes)
	if _, err := io.ReadFull(&deterministicRandReader{}, expectedRand); err != nil {
		t.Fatalf("unexpected deterministic rand error: %v", err)
	}
	if !bytes.Equal(disk.data, expectedRand) {
		t.Fatalf("final disk contents do not match deterministic RandReader bytes")
	}

	if len(res.Passes) != 3 {
		t.Fatalf("len(Passes) = %d, want 3", len(res.Passes))
	}
	wantPatterns := []string{"0x00", "0xFF", "crypto/rand"}
	for i, wantPat := range wantPatterns {
		ps := res.Passes[i]
		if ps.Index != i+1 || ps.Pattern != wantPat || ps.State != "completed" ||
			ps.BytesWritten != sizeBytes || ps.BytesVerified != sizeBytes || ps.Mismatches != 0 {
			t.Fatalf("Passes[%d] = %+v, unexpected status", i, ps)
		}
	}
	if alloc.allocCalls != 2 || alloc.releaseCalls != 2 {
		t.Fatalf("allocator alloc=%d release=%d, want 2/2", alloc.allocCalls, alloc.releaseCalls)
	}
}

func TestRunOverwrite_RejectsMisalignedCapacityAndNonHDD(t *testing.T) {
	t.Run("misaligned_capacity_1000_bytes", func(t *testing.T) {
		disk := newFakeRawDisk(1000, 512, 0xAA)
		drive := sampleHDDDrive(1000, 512)
		res := RunOverwrite(context.Background(), drive, disk, MethodLevel1, OverwriteOptions{}, nil)
		if res.Outcome != OutcomeFailed {
			t.Fatalf("Outcome = %q, want %q", res.Outcome, OutcomeFailed)
		}
		if len(disk.writeCalls) != 0 || disk.readCalls != 0 || disk.flushCalls != 0 {
			t.Fatalf("expected 0 disk ops on misaligned capacity, got w=%d r=%d f=%d",
				len(disk.writeCalls), disk.readCalls, disk.flushCalls)
		}
	})

	t.Run("zero_capacity_or_sector", func(t *testing.T) {
		disk := newFakeRawDisk(0, 512, 0x00)
		drive := sampleHDDDrive(0, 512)
		res := RunOverwrite(context.Background(), drive, disk, MethodLevel1, OverwriteOptions{}, nil)
		if res.Outcome != OutcomeFailed || len(disk.writeCalls) != 0 {
			t.Fatalf("expected OutcomeFailed with 0 writes for zero capacity, got %+v", res)
		}

		diskZeroSec := newFakeRawDisk(1048576, 0, 0x00)
		driveZeroSec := sampleHDDDrive(1048576, 0)
		res2 := RunOverwrite(context.Background(), driveZeroSec, diskZeroSec, MethodLevel1, OverwriteOptions{}, nil)
		if res2.Outcome != OutcomeFailed || len(diskZeroSec.writeCalls) != 0 {
			t.Fatalf("expected OutcomeFailed with 0 writes for zero sector size, got %+v", res2)
		}
	})

	t.Run("non_hdd_media_rejected", func(t *testing.T) {
		for _, media := range []discovery.MediaType{
			discovery.MediaSSD,
			discovery.MediaNVMe,
			discovery.MediaSCM,
			discovery.MediaUnknown,
		} {
			disk := newFakeRawDisk(1048576, 512, 0xAA)
			drive := sampleHDDDrive(1048576, 512)
			drive.Identity.Media = media
			res := RunOverwrite(context.Background(), drive, disk, MethodLevel1, OverwriteOptions{}, nil)
			if res.Outcome != OutcomeFailed || len(disk.writeCalls) != 0 {
				t.Fatalf("expected OutcomeFailed with 0 writes for %s, got Outcome=%q writes=%d",
					media, res.Outcome, len(disk.writeCalls))
			}
		}
	})

	t.Run("removable_flash_level1_with_tail_chunk_succeeds_and_includes_wear_leveling_scope", func(t *testing.T) {
		const sizeBytes uint64 = 1048576 + 749568 // 1 MiB + 732 KiB tail (non-1 MiB multiple, 3512 sectors)
		const sector uint32 = 512

		disk := newFakeRawDisk(sizeBytes, sector, 0x5A)
		drive := sampleRemovableFlashDrive(sizeBytes, sector)
		res := RunOverwrite(context.Background(), drive, disk, MethodLevel1, OverwriteOptions{}, nil)

		if res.Outcome != OutcomeCompleted {
			t.Fatalf("Outcome = %q, want %q (err=%q)", res.Outcome, OutcomeCompleted, res.ErrMessage)
		}
		if len(disk.writeCalls) != 2 {
			t.Fatalf("writeCalls = %d, want 2 (1 MiB + 749568 B tail)", len(disk.writeCalls))
		}
		if disk.writeCalls[0].length != 1048576 || disk.writeCalls[1].length != 749568 {
			t.Fatalf("chunk lengths = (%d, %d), want (1048576, 749568)", disk.writeCalls[0].length, disk.writeCalls[1].length)
		}
		for i, b := range disk.data {
			if b != 0x00 {
				t.Fatalf("disk byte[%d] = 0x%02X, want 0x00", i, b)
			}
		}
		const wantScope = "Host-addressable area, LBA 0 to 3,511. Removable flash wear leveling, spare blocks, and remapped areas are not accessible to host overwrite and were not verified."
		if res.VerificationScope != wantScope {
			t.Fatalf("VerificationScope = %q, want %q", res.VerificationScope, wantScope)
		}
	})

	t.Run("ineligible_drive_rejected", func(t *testing.T) {
		disk := newFakeRawDisk(1048576, 512, 0xAA)
		drive := sampleHDDDrive(1048576, 512)
		drive.Eligibility = discovery.Protected
		res := RunOverwrite(context.Background(), drive, disk, MethodLevel1, OverwriteOptions{}, nil)
		if res.Outcome != OutcomeFailed || len(disk.writeCalls) != 0 {
			t.Fatalf("expected OutcomeFailed with 0 writes for Protected drive, got Outcome=%q writes=%d",
				res.Outcome, len(disk.writeCalls))
		}
	})

	t.Run("rand_reader_error_fails_cleanly", func(t *testing.T) {
		const sizeBytes uint64 = 1048576
		disk := newFakeRawDisk(sizeBytes, 512, 0xAA)
		drive := sampleHDDDrive(sizeBytes, 512)
		res := RunOverwrite(context.Background(), drive, disk, MethodLevel2, OverwriteOptions{
			RandReader: failingRandReader{err: errors.New("entropy exhausted")},
		}, nil)
		if res.Outcome != OutcomeFailed {
			t.Fatalf("Outcome = %q, want %q", res.Outcome, OutcomeFailed)
		}
		if !strings.Contains(res.ErrMessage, "entropy exhausted") {
			t.Fatalf("ErrMessage = %q, want entropy error", res.ErrMessage)
		}
	})

	t.Run("post_size_read_prevalidation_failures_report_zero_verified_lbas", func(t *testing.T) {
		const wantScope = "No host-addressable LBAs verified (pre-flight validation failed)."

		diskAlloc := newFakeRawDisk(1048576, 512, 0xAA)
		driveAlloc := sampleHDDDrive(1048576, 512)
		resAlloc := RunOverwrite(context.Background(), driveAlloc, diskAlloc, MethodLevel1, OverwriteOptions{
			Allocator: failingAllocator{err: errors.New("virtualalloc denied")},
		}, nil)
		if resAlloc.Outcome != OutcomeFailed || len(diskAlloc.writeCalls) != 0 {
			t.Fatalf("expected OutcomeFailed with 0 writes on allocator error, got %+v", resAlloc)
		}
		if resAlloc.VerificationScope != wantScope {
			t.Fatalf("allocator fail VerificationScope = %q, want %q", resAlloc.VerificationScope, wantScope)
		}

		diskMismatch := newFakeRawDisk(1048576, 512, 0xAA)
		driveMismatch := sampleHDDDrive(2097152, 512)
		resMismatch := RunOverwrite(context.Background(), driveMismatch, diskMismatch, MethodLevel1, OverwriteOptions{}, nil)
		if resMismatch.Outcome != OutcomeFailed || len(diskMismatch.writeCalls) != 0 {
			t.Fatalf("expected OutcomeFailed with 0 writes on capacity mismatch, got %+v", resMismatch)
		}
		if resMismatch.VerificationScope != wantScope {
			t.Fatalf("capacity mismatch VerificationScope = %q, want %q", resMismatch.VerificationScope, wantScope)
		}
	})
}

func TestRunOverwrite_ReadBackMismatchStopsImmediatelyWithExactLBA(t *testing.T) {
	const sizeBytes uint64 = 3 * 1048576 // 3 MiB = 3 chunks
	const sector uint32 = 512
	const flipRelative = 512
	const flipAbsolute uint64 = 1048576 + flipRelative

	disk := newFakeRawDisk(sizeBytes, sector, 0xAA)
	drive := sampleHDDDrive(sizeBytes, sector)

	// Pass 1 has 3 read calls (indices 0, 1, 2). Pass 2 chunk 0 is read index 3; Pass 2 chunk 1 is read index 4.
	disk.flipReadByte = func(readCallIdx int, off int64, buf []byte) {
		if readCallIdx == 4 && off == 1048576 {
			buf[flipRelative] ^= 0x01
		}
	}

	res := RunOverwrite(context.Background(), drive, disk, MethodLevel2, OverwriteOptions{
		RandReader: &deterministicRandReader{},
	}, nil)

	if res.Outcome != OutcomeFailed {
		t.Fatalf("Outcome = %q, want %q", res.Outcome, OutcomeFailed)
	}
	if res.Mismatches != 1 {
		t.Fatalf("Mismatches = %d, want 1", res.Mismatches)
	}
	if res.FailedOffset == nil || *res.FailedOffset != flipAbsolute {
		t.Fatalf("FailedOffset = %v, want %d", res.FailedOffset, flipAbsolute)
	}
	wantLBA := flipAbsolute / uint64(sector)
	if res.FailedLBA == nil || *res.FailedLBA != wantLBA {
		t.Fatalf("FailedLBA = %v, want %d", res.FailedLBA, wantLBA)
	}
	if res.FailedChunk == nil || *res.FailedChunk != 1 {
		t.Fatalf("FailedChunk = %v, want 1", res.FailedChunk)
	}
	// Pass 1 wrote 3 chunks, Pass 2 wrote chunks 0 and 1 -> total 5 writes; chunk 2 of Pass 2 and Pass 3 never started.
	if len(disk.writeCalls) != 5 {
		t.Fatalf("writeCalls = %d, want 5 (Pass 1 x3 + Pass 2 chunks 0..1)", len(disk.writeCalls))
	}
	if len(res.Passes) != 3 {
		t.Fatalf("len(Passes) = %d, want 3", len(res.Passes))
	}
	if res.Passes[0].State != "completed" {
		t.Fatalf("Passes[0].State = %q, want completed", res.Passes[0].State)
	}
	if res.Passes[1].State != "failed" || res.Passes[1].Mismatches != 1 {
		t.Fatalf("Passes[1] = %+v, want failed with Mismatches=1", res.Passes[1])
	}
	if res.Passes[2].BytesWritten != 0 || res.Passes[2].BytesVerified != 0 {
		t.Fatalf("Passes[2] should never start, got %+v", res.Passes[2])
	}
}

func TestRunOverwrite_DisconnectAndCancelReturnInconclusive(t *testing.T) {
	const sizeBytes uint64 = 3 * 1048576
	const sector uint32 = 512

	t.Run("disconnect_during_pass_2", func(t *testing.T) {
		disk := newFakeRawDisk(sizeBytes, sector, 0xAA)
		drive := sampleHDDDrive(sizeBytes, sector)

		// Pass 1: writes 0,1,2. Pass 2: write 3 succeeds (chunk 0 verified), write 4 (chunk 1) disconnects.
		disk.onWrite = func(callIdx int, _ []byte, _ int64) (int, error, bool) {
			if callIdx == 4 {
				return 0, fmt.Errorf("WriteFile failed: %w", ErrDeviceDisconnected), true
			}
			return 0, nil, false
		}

		res := RunOverwrite(context.Background(), drive, disk, MethodLevel2, OverwriteOptions{
			RandReader: &deterministicRandReader{},
		}, nil)

		if res.Outcome != OutcomeInconclusive {
			t.Fatalf("Outcome = %q, want %q", res.Outcome, OutcomeInconclusive)
		}
		if res.LastVerifiedOffset != 1048576 {
			t.Fatalf("LastVerifiedOffset = %d, want 1048576", res.LastVerifiedOffset)
		}
		if res.Passes[2].BytesWritten != 0 {
			t.Fatalf("Pass 3 must not start after disconnect, got %+v", res.Passes[2])
		}
	})

	t.Run("cancel_ctx_after_chunk_0", func(t *testing.T) {
		disk := newFakeRawDisk(sizeBytes, sector, 0xAA)
		drive := sampleHDDDrive(sizeBytes, sector)
		ctx, cancel := context.WithCancel(context.Background())

		disk.onRead = func(callIdx int, p []byte, off int64) (int, error, bool) {
			if callIdx == 0 {
				// Cancel right after chunk 0 finishes read-back.
				copy(p, disk.data[off:off+int64(len(p))])
				cancel()
				return len(p), nil, true
			}
			return 0, nil, false
		}

		res := RunOverwrite(ctx, drive, disk, MethodLevel1, OverwriteOptions{}, nil)
		if res.Outcome != OutcomeInconclusive {
			t.Fatalf("Outcome = %q, want %q", res.Outcome, OutcomeInconclusive)
		}
		if res.LastVerifiedOffset != 1048576 {
			t.Fatalf("LastVerifiedOffset = %d, want 1048576", res.LastVerifiedOffset)
		}
		if len(disk.writeCalls) != 1 {
			t.Fatalf("writeCalls = %d, want 1 (must stop before chunk 1)", len(disk.writeCalls))
		}
	})

	t.Run("short_write_and_short_read_fail", func(t *testing.T) {
		diskShortW := newFakeRawDisk(sizeBytes, sector, 0xAA)
		drive := sampleHDDDrive(sizeBytes, sector)
		diskShortW.onWrite = func(callIdx int, _ []byte, _ int64) (int, error, bool) {
			return 4096, nil, true
		}
		resW := RunOverwrite(context.Background(), drive, diskShortW, MethodLevel1, OverwriteOptions{}, nil)
		if resW.Outcome != OutcomeFailed {
			t.Fatalf("short write Outcome = %q, want %q", resW.Outcome, OutcomeFailed)
		}

		diskShortR := newFakeRawDisk(sizeBytes, sector, 0xAA)
		diskShortR.onRead = func(callIdx int, _ []byte, _ int64) (int, error, bool) {
			return 4096, nil, true
		}
		resR := RunOverwrite(context.Background(), drive, diskShortR, MethodLevel1, OverwriteOptions{}, nil)
		if resR.Outcome != OutcomeFailed {
			t.Fatalf("short read Outcome = %q, want %q", resR.Outcome, OutcomeFailed)
		}
	})

	t.Run("cancel_between_pass_1_and_pass_2", func(t *testing.T) {
		disk := newFakeRawDisk(1048576, sector, 0xAA)
		drive := sampleHDDDrive(1048576, sector)
		ctx, cancel := context.WithCancel(context.Background())
		disk.onRead = func(callIdx int, p []byte, off int64) (int, error, bool) {
			if callIdx == 0 {
				copy(p, disk.data[off:off+int64(len(p))])
				cancel()
				return len(p), nil, true
			}
			return 0, nil, false
		}
		res := RunOverwrite(ctx, drive, disk, MethodLevel2, OverwriteOptions{}, nil)
		if res.Outcome != OutcomeInconclusive {
			t.Fatalf("Outcome = %q, want %q", res.Outcome, OutcomeInconclusive)
		}
		if res.LastVerifiedOffset != 0 {
			t.Fatalf("LastVerifiedOffset at start of Pass 2 = %d, want 0", res.LastVerifiedOffset)
		}
		if res.Passes[0].State != "completed" || res.Passes[1].BytesWritten != 0 {
			t.Fatalf("unexpected pass states: %+v", res.Passes)
		}
		if res.ProgressPercent < 33.0 || res.ProgressPercent > 34.0 {
			t.Fatalf("ProgressPercent = %v, want ~33.33%%", res.ProgressPercent)
		}
	})
}

func TestRunNativeSanitize_NVMeAndSATAAndNoFallbackOnError(t *testing.T) {
	t.Run("nvme_block_erase_succeeds", func(t *testing.T) {
		drive := sampleNVMeDrive(discovery.SanitizeBlockErase)
		disk := newFakeRawDisk(drive.Identity.CapacityBytes%10485760+1048576, 512, 0x00)
		var progress []WipeProgress

		res := RunNativeSanitize(context.Background(), drive, disk, func(p WipeProgress) {
			progress = append(progress, p)
		})

		if res.Outcome != OutcomeCompleted {
			t.Fatalf("Outcome = %q, want %q (err=%q)", res.Outcome, OutcomeCompleted, res.ErrMessage)
		}
		if res.Method != MethodNativeSanitize {
			t.Fatalf("Method = %q, want %q", res.Method, MethodNativeSanitize)
		}
		if len(disk.reinitCalls) != 1 {
			t.Fatalf("reinitCalls = %d, want 1", len(disk.reinitCalls))
		}
		call := disk.reinitCalls[0]
		if call.method != discovery.SanitizeBlockErase || call.timeoutSec != 3600 || call.disallowUnrestrictedExit {
			t.Fatalf("ReinitializeMedia call = %+v, want (block_erase, 3600, false)", call)
		}
		if len(disk.writeCalls) != 0 {
			t.Fatalf("WriteAt must never be called during native sanitize, got %d", len(disk.writeCalls))
		}
		if len(progress) == 0 {
			t.Fatalf("expected progress emissions during native sanitize")
		}
		for i, p := range progress {
			if p.CancelAllowed {
				t.Fatalf("progress[%d].CancelAllowed = true, want false before/during firmware IOCTL", i)
			}
		}
		if !strings.Contains(res.VerificationScope, "IOCTL_STORAGE_REINITIALIZE_MEDIA") {
			t.Fatalf("VerificationScope = %q, expected IOCTL_STORAGE_REINITIALIZE_MEDIA mention", res.VerificationScope)
		}
	})

	t.Run("sata_error_never_falls_back_to_overwrite", func(t *testing.T) {
		drive := sampleSATASSDDrive()
		disk := newFakeRawDisk(1048576, 512, 0x00)
		disk.onReinit = func(_ discovery.SanitizeMethod, _ uint32, _ bool) error {
			return errors.New("ERROR_NOT_SUPPORTED")
		}

		res := RunNativeSanitize(context.Background(), drive, disk, nil)
		if res.Outcome != OutcomeFailed {
			t.Fatalf("Outcome = %q, want %q", res.Outcome, OutcomeFailed)
		}
		if len(disk.writeCalls) != 0 {
			t.Fatalf("WriteAt call count = %d, want 0 (must NEVER fall back to overwrite)", len(disk.writeCalls))
		}
		if len(disk.reinitCalls) != 1 || disk.reinitCalls[0].method != discovery.SanitizeSATADefault {
			t.Fatalf("reinitCalls = %+v, want 1 SATA default call", disk.reinitCalls)
		}
	})

	t.Run("disconnect_during_ioctl_returns_inconclusive", func(t *testing.T) {
		drive := sampleNVMeDrive(discovery.SanitizeCryptoErase)
		disk := newFakeRawDisk(1048576, 512, 0x00)
		disk.onReinit = func(_ discovery.SanitizeMethod, _ uint32, _ bool) error {
			return fmt.Errorf("ioctl failed: %w", ErrDeviceDisconnected)
		}

		res := RunNativeSanitize(context.Background(), drive, disk, nil)
		if res.Outcome != OutcomeInconclusive {
			t.Fatalf("Outcome = %q, want %q", res.Outcome, OutcomeInconclusive)
		}
		if len(disk.writeCalls) != 0 {
			t.Fatalf("WriteAt call count = %d, want 0", len(disk.writeCalls))
		}
	})

	t.Run("hdd_rejected_with_zero_ioctl_calls", func(t *testing.T) {
		drive := sampleHDDDrive(1048576, 512)
		disk := newFakeRawDisk(1048576, 512, 0x00)

		res := RunNativeSanitize(context.Background(), drive, disk, nil)
		if res.Outcome != OutcomeFailed {
			t.Fatalf("Outcome = %q, want %q", res.Outcome, OutcomeFailed)
		}
		if len(disk.reinitCalls) != 0 || len(disk.writeCalls) != 0 {
			t.Fatalf("expected 0 IOCTL and 0 write calls on HDD, got reinit=%d write=%d",
				len(disk.reinitCalls), len(disk.writeCalls))
		}
	})

	t.Run("empty_eligibility_rejected_with_zero_ioctl_calls", func(t *testing.T) {
		drive := sampleNVMeDrive(discovery.SanitizeBlockErase)
		drive.Eligibility = ""
		disk := newFakeRawDisk(1048576, 512, 0x00)

		res := RunNativeSanitize(context.Background(), drive, disk, nil)
		if res.Outcome != OutcomeFailed {
			t.Fatalf("Outcome = %q, want %q", res.Outcome, OutcomeFailed)
		}
		if !strings.Contains(strings.ToLower(res.ErrMessage), "eligibility") {
			t.Fatalf("ErrMessage = %q, expected eligibility rejection", res.ErrMessage)
		}
		if len(disk.reinitCalls) != 0 || len(disk.writeCalls) != 0 {
			t.Fatalf("expected 0 IOCTL and 0 write calls on empty eligibility, got reinit=%d write=%d",
				len(disk.reinitCalls), len(disk.writeCalls))
		}
	})
}

func TestWindowsBufferAllocatorAndIOCTLConstants(t *testing.T) {
	if ioctlStorageReinitializeMedia != 0x002D9640 {
		t.Fatalf("ioctlStorageReinitializeMedia = 0x%08X, want 0x002D9640", ioctlStorageReinitializeMedia)
	}
	if fsctlAllowExtendedDasdIO != 0x00090083 {
		t.Fatalf("fsctlAllowExtendedDasdIO = 0x%08X, want 0x00090083", fsctlAllowExtendedDasdIO)
	}
	if sz := unsafe.Sizeof(storageReinitializeMedia{}); sz != 16 {
		t.Fatalf("sizeof(storageReinitializeMedia) = %d, want 16", sz)
	}

	payload, err := buildStorageReinitializeMedia(discovery.SanitizeBlockErase, 3600, false)
	if err != nil {
		t.Fatalf("buildStorageReinitializeMedia error: %v", err)
	}
	if payload.Version != 16 || payload.Size != 16 || payload.TimeoutInSeconds != 3600 || payload.SanitizeOption != 1 {
		t.Fatalf("unexpected payload: %+v", payload)
	}

	payloadCryptoDisallow, err := buildStorageReinitializeMedia(discovery.SanitizeCryptoErase, 3600, true)
	if err != nil {
		t.Fatalf("buildStorageReinitializeMedia crypto error: %v", err)
	}
	if payloadCryptoDisallow.SanitizeOption != (2 | (1 << 4)) {
		t.Fatalf("SanitizeOption = 0x%X, want 0x%X", payloadCryptoDisallow.SanitizeOption, 2|(1<<4))
	}

	alloc := newDefaultBufferAllocator()
	buf, release, err := alloc.Alloc(DefaultChunkSize)
	if err != nil {
		t.Fatalf("VirtualAlloc error: %v", err)
	}
	defer release()
	if len(buf) != DefaultChunkSize {
		t.Fatalf("len(buf) = %d, want %d", len(buf), DefaultChunkSize)
	}
	addr := uintptr(unsafe.Pointer(&buf[0]))
	if addr%4096 != 0 {
		t.Fatalf("VirtualAlloc buffer addr 0x%X is not 4096-byte page aligned", addr)
	}
	// Verify memory is writable and readable, and release is idempotent.
	buf[0] = 0x5A
	buf[len(buf)-1] = 0xA5
	release()
	release()

	for _, dcErr := range []error{
		windows.ERROR_DEVICE_NOT_CONNECTED,
		windows.ERROR_NO_SUCH_DEVICE,
		windows.ERROR_BAD_UNIT,
		windows.ERROR_DEV_NOT_EXIST,
	} {
		wrapped := classifyWindowsErr("WriteFile", dcErr)
		if !errors.Is(wrapped, ErrDeviceDisconnected) {
			t.Fatalf("expected %v to wrap ErrDeviceDisconnected, got %v", dcErr, wrapped)
		}
	}
	nonDisconnect := classifyWindowsErr("WriteFile", windows.ERROR_NOT_SUPPORTED)
	if errors.Is(nonDisconnect, ErrDeviceDisconnected) {
		t.Fatalf("ERROR_NOT_SUPPORTED must not wrap ErrDeviceDisconnected")
	}

	if _, err := OpenRawDiskWindows("", discovery.StableIdentity{Serial: "ABC", CapacityBytes: 512}); err == nil {
		t.Fatalf("expected error for empty devicePath")
	}
	if _, err := OpenRawDiskWindows(`\\.\PHYSICALDRIVE99`, discovery.StableIdentity{}); err == nil {
		t.Fatalf("expected error for empty StableIdentity")
	}
}

func TestVerifyOpenedHandleIdentity(t *testing.T) {
	expected := discovery.StableIdentity{
		Serial:        "WD-123456",
		Model:         "WDC WD2003FZEX",
		CapacityBytes: 2000398934016,
		Bus:           discovery.BusSATA,
		Media:         discovery.MediaHDD,
	}
	if err := verifyOpenedHandleIdentity("WDC WD2003FZEX", "wd-123456", discovery.BusSATA, 2000398934016, nil, expected, `\\.\PHYSICALDRIVE1`); err != nil {
		t.Fatalf("expected matching identity to pass, got %v", err)
	}
	if err := verifyOpenedHandleIdentity("WDC WD2003FZEX", "WRONG", discovery.BusSATA, 2000398934016, nil, expected, `\\.\PHYSICALDRIVE1`); err == nil {
		t.Fatalf("expected serial mismatch error")
	}
	if err := verifyOpenedHandleIdentity("WDC WD2003FZEX", "", discovery.BusSATA, 2000398934016, nil, expected, `\\.\PHYSICALDRIVE1`); err == nil {
		t.Fatalf("expected missing serial error")
	}
	if err := verifyOpenedHandleIdentity("WDC WD2003FZEX", "WD-123456", discovery.BusSATA, 1000, nil, expected, `\\.\PHYSICALDRIVE1`); err == nil {
		t.Fatalf("expected capacity mismatch error")
	}
	if err := verifyOpenedHandleIdentity("Seagate Barracuda", "WD-123456", discovery.BusSATA, 2000398934016, nil, expected, `\\.\PHYSICALDRIVE1`); err == nil {
		t.Fatalf("expected model mismatch error")
	}
	if err := verifyOpenedHandleIdentity("WDC WD2003FZEX", "WD-123456", discovery.BusUSB, 2000398934016, nil, expected, `\\.\PHYSICALDRIVE1`); err == nil {
		t.Fatalf("expected bus mismatch error")
	}

	uidExpected := discovery.StableIdentity{
		UniqueID:      "naa.50014EE265432100",
		Model:         "Samsung SSD 990 PRO",
		CapacityBytes: 1000204886016,
		Bus:           discovery.BusNVMe,
		Media:         discovery.MediaNVMe,
	}
	if err := verifyOpenedHandleIdentity("NVMe Samsung SSD 990 PRO", "", discovery.BusNVMe, 1000204886016, []string{"50014EE265432100"}, uidExpected, `\\.\PHYSICALDRIVE2`); err != nil {
		t.Fatalf("expected matching UniqueID + vendor-prefixed model to pass, got %v", err)
	}
	if err := verifyOpenedHandleIdentity("NVMe Samsung SSD 990 PRO", "", discovery.BusNVMe, 1000204886016, []string{"DEADBEEF00000000"}, uidExpected, `\\.\PHYSICALDRIVE2`); err == nil {
		t.Fatalf("expected UniqueID mismatch error")
	}
}

func TestStorageDeviceIDPropertyAndVPD83AssociationFiltering(t *testing.T) {
	if storageDeviceIDProperty != 2 {
		t.Fatalf("storageDeviceIDProperty = %d, want 2 (StorageDeviceIdProperty)", storageDeviceIDProperty)
	}

	buildIdent := func(codeSet uint32, idType uint32, assoc uint32, payload []byte) []byte {
		recLen := 16 + len(payload)
		if rem := recLen % 4; rem != 0 {
			recLen += 4 - rem
		}
		rec := make([]byte, recLen)
		binary.LittleEndian.PutUint32(rec[0:4], codeSet)
		binary.LittleEndian.PutUint32(rec[4:8], idType)
		binary.LittleEndian.PutUint16(rec[8:10], uint16(len(payload)))
		binary.LittleEndian.PutUint16(rec[10:12], uint16(recLen))
		binary.LittleEndian.PutUint32(rec[12:16], assoc)
		copy(rec[16:], payload)
		return rec
	}

	portIdent := buildIdent(1, 3, 1, []byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88}) // StorageIdAssocPort -> skip
	targetIdent := buildIdent(2, 8, 2, []byte("iqn.2026-01.target.port"))                    // StorageIdAssocTarget -> skip
	devIdent := buildIdent(1, 3, 0, []byte{0x50, 0x01, 0x4E, 0xE2, 0x65, 0x43, 0x21, 0x00})  // StorageIdAssocDevice -> keep
	devASCII := buildIdent(2, 8, 0, []byte("eui.002538B511B01234\x00"))                      // StorageIdAssocDevice -> keep

	body := append(append(append(portIdent, targetIdent...), devIdent...), devASCII...)
	desc := make([]byte, 12+len(body))
	binary.LittleEndian.PutUint32(desc[0:4], 1)
	binary.LittleEndian.PutUint32(desc[4:8], uint32(len(desc)))
	binary.LittleEndian.PutUint32(desc[8:12], 4)
	copy(desc[12:], body)

	got := discovery.ParseStorageDeviceIDDescriptor(desc)
	joined := strings.Join(got, ",")
	if strings.Contains(joined, "1122334455667788") || strings.Contains(joined, "iqn.2026-01.target.port") {
		t.Fatalf("non-device Association identifiers must be filtered out, got %v", got)
	}
	if !discovery.MatchesAnyUniqueID("naa.50014EE265432100", got) {
		t.Fatalf("expected device NAA identifier in %v", got)
	}
	if !discovery.MatchesAnyUniqueID("eui.002538B511B01234", got) {
		t.Fatalf("expected device ASCII EUI identifier in %v", got)
	}
}

func TestRunOverwrite_FastWipeWritesFullZeroPassFlushesOnceAndSkipsReadBack(t *testing.T) {
	const diskSize = DefaultFastChunkSize + (DefaultChunkSize / 2) // 4.5 MiB (non-4 MiB multiple)
	const sectorSize = 512

	t.Run("hdd_completed_single_flush_zero_reads", func(t *testing.T) {
		disk := newFakeRawDisk(diskSize, sectorSize, 0xA5)
		drive := sampleHDDDrive(diskSize, sectorSize)
		alloc := &trackingAllocator{}
		res := RunOverwrite(context.Background(), drive, disk, MethodFast, OverwriteOptions{
			Allocator: alloc,
		}, nil)
		if alloc.allocCalls != 1 || alloc.releaseCalls != 1 {
			t.Fatalf("alloc/release calls = (%d, %d), want (1, 1)", alloc.allocCalls, alloc.releaseCalls)
		}
		if len(alloc.sizes) != 1 || alloc.sizes[0] != DefaultFastChunkSize {
			t.Fatalf("allocated buffer sizes = %v, want [%d] (4 MiB fast chunk)", alloc.sizes, DefaultFastChunkSize)
		}

		if res.Outcome != OutcomeCompleted {
			t.Fatalf("Outcome = %q, want %q (err=%q)", res.Outcome, OutcomeCompleted, res.ErrMessage)
		}
		if res.Headline != "Fast wipe completed" {
			t.Fatalf("Headline = %q, want %q", res.Headline, "Fast wipe completed")
		}
		if disk.readCalls != 0 {
			t.Fatalf("ReadAt calls = %d, want 0 (Fast wipe must skip read-back)", disk.readCalls)
		}
		if disk.flushCalls != 1 {
			t.Fatalf("Flush calls = %d, want 1 (single end-of-pass flush)", disk.flushCalls)
		}
		if len(disk.writeCalls) != 2 {
			t.Fatalf("WriteAt chunk count = %d, want 2 (4 MiB, 0.5 MiB)", len(disk.writeCalls))
		}
		for i, b := range disk.data {
			if b != 0x00 {
				t.Fatalf("byte %d = 0x%02X, want 0x00", i, b)
			}
		}
		if res.LastVerifiedOffset != 0 {
			t.Fatalf("LastVerifiedOffset = %d, want 0 (no read-back)", res.LastVerifiedOffset)
		}
		if len(res.Passes) != 1 || res.Passes[0].BytesWritten != diskSize || res.Passes[0].BytesVerified != 0 {
			t.Fatalf("unexpected pass stats: %+v", res.Passes)
		}
		if !strings.Contains(res.VerificationScope, "No read-back verification was performed") || !strings.Contains(res.VerificationScope, "LBA 0 to 9,215") {
			t.Fatalf("unexpected VerificationScope: %q", res.VerificationScope)
		}
	})

	t.Run("write_through_context_flag", func(t *testing.T) {
		if WriteThroughDisabled(context.Background()) {
			t.Fatalf("expected WriteThroughDisabled == false by default")
		}
		if !WriteThroughDisabled(WithWriteThroughDisabled(context.Background())) {
			t.Fatalf("expected WriteThroughDisabled == true when wrapped")
		}
	})

	t.Run("removable_flash_includes_wear_leveling_caveat", func(t *testing.T) {
		disk := newFakeRawDisk(diskSize, sectorSize, 0xCC)
		drive := sampleHDDDrive(diskSize, sectorSize)
		drive.Identity.Bus = discovery.BusUSB
		drive.Identity.Media = discovery.MediaRemovableFlash
		drive.IsUSB = true
		drive.IsRemovable = true

		alloc := &trackingAllocator{}
		res := RunOverwrite(context.Background(), drive, disk, MethodFast, OverwriteOptions{
			Allocator: alloc,
		}, nil)
		if alloc.allocCalls != 1 || alloc.releaseCalls != 1 {
			t.Fatalf("alloc/release calls = (%d, %d), want (1, 1)", alloc.allocCalls, alloc.releaseCalls)
		}
		if res.Outcome != OutcomeCompleted {
			t.Fatalf("Outcome = %q, want %q (err=%q)", res.Outcome, OutcomeCompleted, res.ErrMessage)
		}
		if !strings.Contains(res.VerificationScope, "No read-back verification was performed") ||
			!strings.Contains(res.VerificationScope, "Removable flash wear leveling") {
			t.Fatalf("unexpected flash VerificationScope: %q", res.VerificationScope)
		}
	})

	t.Run("end_of_pass_flush_error_fails_wipe", func(t *testing.T) {
		disk := newFakeRawDisk(diskSize, sectorSize, 0xA5)
		disk.onFlush = func(_ int) error {
			return errors.New("controller flush failure")
		}
		drive := sampleHDDDrive(diskSize, sectorSize)
		alloc := &trackingAllocator{}
		res := RunOverwrite(context.Background(), drive, disk, MethodFast, OverwriteOptions{
			Allocator: alloc,
		}, nil)
		if alloc.allocCalls != 1 || alloc.releaseCalls != 1 {
			t.Fatalf("alloc/release calls = (%d, %d), want (1, 1)", alloc.allocCalls, alloc.releaseCalls)
		}
		if res.Outcome != OutcomeFailed {
			t.Fatalf("Outcome = %q, want %q", res.Outcome, OutcomeFailed)
		}
	})
}

// Package reporting formats deterministic, auditable plain-text and structured wipe reports.
package reporting

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"cleanslate/internal/discovery"
	"cleanslate/internal/platform"
	"cleanslate/internal/wipeengine"
)

const defaultToolVersion = "Clean Slate 1.0.0"

// ReportRow represents a single aligned key/value line in a wipe report.
type ReportRow struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// WipeReport holds the generated report filename, normalized terminal outcome,
// structured rows for UI preview, and Windows CRLF plain-text output.
type WipeReport struct {
	Filename  string      `json:"filename"`
	Outcome   string      `json:"outcome"`
	Rows      []ReportRow `json:"rows"`
	PlainText string      `json:"plainText"`
}

// DefaultFilename returns the deterministic Clean Slate report filename for t.
func DefaultFilename(t time.Time) string {
	return fmt.Sprintf("cleanslate-%s.txt", t.Format("20060102-150405"))
}

// BuildReport constructs a deterministic, honest WipeReport from drive identity,
// wipe execution telemetry, host status, tool version, and report creation time.
func BuildReport(
	drive discovery.DriveInfo,
	res wipeengine.WipeResult,
	host platform.HostStatus,
	toolVersion string,
	now time.Time,
) WipeReport {
	if now.IsZero() {
		now = time.Now()
	}

	outcome := normalizeOutcome(res.Outcome)
	ver := strings.TrimSpace(toolVersion)
	if ver == "" {
		ver = defaultToolVersion
	}

	rows := make([]ReportRow, 0, 24)
	rows = append(rows,
		ReportRow{Key: "Outcome", Value: outcome},
		ReportRow{Key: "Report created", Value: now.Format("2006-01-02 15:04:05 -07:00")},
		ReportRow{Key: "Target model", Value: valueOrDefault(drive.Identity.Model, "Unknown")},
	)

	rows = appendIdentityRows(rows, drive)
	rows = appendMethodAndPassRows(rows, drive, res)
	rows = appendTimingAndProgressRows(rows, res, outcome)
	rows = appendErrorAndScopeRows(rows, drive, res, outcome)
	rows = append(rows,
		ReportRow{Key: "Host", Value: formatHost(host)},
		ReportRow{Key: "Tool version", Value: ver},
	)

	for i := range rows {
		rows[i].Key = sanitizeLineValue(rows[i].Key)
		rows[i].Value = sanitizeLineValue(rows[i].Value)
	}

	return WipeReport{
		Filename:  DefaultFilename(now),
		Outcome:   outcome,
		Rows:      rows,
		PlainText: renderPlainText(rows),
	}
}

func appendIdentityRows(rows []ReportRow, drive discovery.DriveInfo) []ReportRow {
	serial := strings.TrimSpace(drive.Identity.Serial)
	uid := strings.TrimSpace(drive.Identity.UniqueID)

	if serial != "" {
		rows = append(rows, ReportRow{Key: "Serial", Value: serial})
		if uid != "" && !strings.EqualFold(uid, serial) {
			rows = append(rows, ReportRow{Key: "Unique ID", Value: uid})
		}
	} else if uid != "" {
		rows = append(rows, ReportRow{Key: "Serial", Value: uid})
	} else {
		rows = append(rows, ReportRow{Key: "Serial", Value: "Unavailable"})
	}

	devicePath := strings.TrimSpace(drive.DevicePath)
	if devicePath == "" {
		devicePath = fmt.Sprintf(`\\.\PHYSICALDRIVE%d`, drive.DiskNumber)
	}

	return append(rows,
		ReportRow{Key: "Capacity", Value: formatCapacity(drive.Identity.CapacityBytes)},
		ReportRow{Key: "Bus / media", Value: formatBusMedia(drive)},
		ReportRow{Key: "Device path", Value: devicePath},
	)
}

func appendMethodAndPassRows(rows []ReportRow, drive discovery.DriveInfo, res wipeengine.WipeResult) []ReportRow {
	switch res.Method {
	case wipeengine.MethodFast:
		rows = append(rows,
			ReportRow{Key: "Method", Value: "Fast wipe, single-pass zero overwrite (0x00, no read-back)"},
			ReportRow{Key: "", Value: "Note: fast single-pass overwrite flushed at end of pass; read-back verification was skipped."},
		)
	case wipeengine.MethodLevel1:
		rows = append(rows, ReportRow{Key: "Method", Value: "Level 1, single-pass zero overwrite (0x00)"})
	case wipeengine.MethodLevel2:
		rows = append(rows,
			ReportRow{Key: "Method", Value: "Level 2, legacy three-pass overwrite"},
			ReportRow{Key: "", Value: "Note: legacy three-pass overwrite profile — not a DoD certification and not required by current NIST guidance."},
		)
	case wipeengine.MethodNativeSanitize:
		rows = append(rows, ReportRow{Key: "Method", Value: "Device-native sanitize (Windows IOCTL_STORAGE_REINITIALIZE_MEDIA)"})
		detail := strings.TrimSpace(res.SanitizeDetail)
		if detail == "" {
			detail = formatDefaultSanitizeDetail(drive.NativeSanitizeMethod)
		}
		rows = append(rows, ReportRow{Key: "Sanitize detail", Value: detail})
	default:
		rows = append(rows, ReportRow{Key: "Method", Value: valueOrDefault(string(res.Method), "Unknown")})
	}

	if res.Method != wipeengine.MethodNativeSanitize {
		for _, p := range res.Passes {
			key := fmt.Sprintf("Pass %d", p.Index)
			if p.Index <= 0 {
				key = valueOrDefault(p.Name, "Pass")
			}
			rows = append(rows, ReportRow{Key: key, Value: formatPassStatus(p, res.Method == wipeengine.MethodFast)})
		}
	}
	return rows
}

func appendTimingAndProgressRows(rows []ReportRow, res wipeengine.WipeResult, outcome string) []ReportRow {
	endKey := "Stopped"
	if outcome == "COMPLETED" {
		endKey = "Ended"
	}

	duration := "Unavailable"
	if !res.StartedAt.IsZero() && !res.EndedAt.IsZero() && !res.EndedAt.Before(res.StartedAt) {
		duration = formatDuration(res.EndedAt.Sub(res.StartedAt))
	}

	rows = append(rows,
		ReportRow{Key: "Started", Value: formatTimestamp(res.StartedAt)},
		ReportRow{Key: endKey, Value: formatTimestamp(res.EndedAt)},
		ReportRow{Key: "Duration", Value: duration},
		ReportRow{Key: "Progress reached", Value: formatProgress(res, outcome)},
	)

	if res.Method == wipeengine.MethodFast && outcome != "COMPLETED" {
		var written uint64
		if len(res.Passes) > 0 {
			written = res.Passes[0].BytesWritten
		}
		rows = append(rows, ReportRow{
			Key:   "Bytes written",
			Value: fmt.Sprintf("%s bytes (read-back skipped)", formatUintComma(written)),
		})
	} else if res.Method != wipeengine.MethodNativeSanitize && outcome != "COMPLETED" {
		rows = append(rows, ReportRow{
			Key:   "Last verified",
			Value: fmt.Sprintf("%s bytes (active pass)", formatUintComma(res.LastVerifiedOffset)),
		})
	}

	if outcome == "FAILED" && (res.FailedOffset != nil || res.FailedLBA != nil || res.FailedChunk != nil) {
		var loc []string
		if res.FailedOffset != nil {
			loc = append(loc, fmt.Sprintf("offset %s bytes", formatUintComma(*res.FailedOffset)))
		}
		if res.FailedLBA != nil {
			loc = append(loc, fmt.Sprintf("LBA %s", formatUintComma(*res.FailedLBA)))
		}
		if res.FailedChunk != nil {
			loc = append(loc, fmt.Sprintf("chunk %s", formatUintComma(*res.FailedChunk)))
		}
		rows = append(rows, ReportRow{Key: "Failure location", Value: strings.Join(loc, ", ")})
	}

	return rows
}

func appendErrorAndScopeRows(rows []ReportRow, drive discovery.DriveInfo, res wipeengine.WipeResult, outcome string) []ReportRow {
	errVal := "None"
	if outcome != "COMPLETED" {
		errVal = strings.TrimSpace(res.ErrMessage)
		if errVal == "" {
			if outcome == "INCONCLUSIVE" {
				errVal = "Operation stopped before completion"
			} else {
				errVal = "Unknown error"
			}
		}
		if res.Mismatches > 0 && !strings.Contains(strings.ToLower(errVal), "mismatch") {
			errVal = fmt.Sprintf("%s (%s mismatched byte(s))", errVal, formatUintComma(res.Mismatches))
		}
	}
	rows = append(rows, ReportRow{Key: "Errors", Value: errVal})

	scopeLines := buildVerificationScopeLines(drive, res, outcome)
	for i, line := range scopeLines {
		key := ""
		if i == 0 {
			key = "Verification scope"
		}
		rows = append(rows, ReportRow{Key: key, Value: line})
	}
	return rows
}

func buildVerificationScopeLines(drive discovery.DriveInfo, res wipeengine.WipeResult, outcome string) []string {
	scope := strings.TrimSpace(res.VerificationScope)
	if scope == "" {
		if res.Method == wipeengine.MethodNativeSanitize {
			if outcome == "COMPLETED" {
				scope = "Windows IOCTL_STORAGE_REINITIALIZE_MEDIA completed without error; firmware executed device-native sanitize. Microsoft notes IOCTL_STORAGE_REINITIALIZE_MEDIA does not guarantee data unrecoverability across all areas of the media."
			} else {
				scope = "Windows IOCTL_STORAGE_REINITIALIZE_MEDIA did not complete successfully; Microsoft does not guarantee data unrecoverability across all areas of the media."
			}
		} else if drive.Identity.Media == discovery.MediaRemovableFlash {
			if drive.LogicalSectorBytes > 0 && drive.Identity.CapacityBytes >= uint64(drive.LogicalSectorBytes) {
				maxLBA := (drive.Identity.CapacityBytes / uint64(drive.LogicalSectorBytes)) - 1
				scope = fmt.Sprintf(
					"Host-addressable area, LBA 0 to %s. Removable flash wear leveling, spare blocks, and remapped areas are not accessible to host overwrite and were not verified.",
					formatUintComma(maxLBA),
				)
			} else {
				scope = "Host-addressable LBA range not determinable. Removable flash wear leveling, spare blocks, and remapped areas are not accessible to host overwrite and were not verified."
			}
		} else if drive.LogicalSectorBytes > 0 && drive.Identity.CapacityBytes >= uint64(drive.LogicalSectorBytes) {
			maxLBA := (drive.Identity.CapacityBytes / uint64(drive.LogicalSectorBytes)) - 1
			scope = fmt.Sprintf(
				"Host-addressable area, LBA 0 to %s. Remapped sectors and host-protected areas are not accessible to the tool and were not verified.",
				formatUintComma(maxLBA),
			)
		} else {
			scope = "Host-addressable LBA range not determinable. Remapped sectors and host-protected areas are not accessible to the tool and were not verified."
		}
	}

	lines := splitSentences(scope)
	lower := strings.ToLower(scope)

	if res.Method == wipeengine.MethodNativeSanitize {
		if !strings.Contains(lower, "does not guarantee") {
			lines = append(lines, "Microsoft notes IOCTL_STORAGE_REINITIALIZE_MEDIA does not guarantee data unrecoverability across all areas of the media.")
		}
	} else if res.Method == wipeengine.MethodFast {
		if !strings.Contains(lower, "no read-back verification") {
			lines = append(lines, "No read-back verification was performed.")
		}
		if drive.Identity.Media == discovery.MediaRemovableFlash {
			if !strings.Contains(lower, "wear leveling") || !strings.Contains(lower, "spare blocks") || !strings.Contains(lower, "remapped") {
				lines = append(lines, "Removable flash wear leveling, spare blocks, and remapped areas are not accessible to host overwrite.")
			}
		} else if !strings.Contains(lower, "remapped") || !strings.Contains(lower, "host-protected") {
			lines = append(lines, "Remapped sectors and host-protected areas are not accessible to the tool.")
		}
	} else if drive.Identity.Media == discovery.MediaRemovableFlash {
		if !strings.Contains(lower, "wear leveling") || !strings.Contains(lower, "spare blocks") || !strings.Contains(lower, "remapped") {
			lines = append(lines, "Removable flash wear leveling, spare blocks, and remapped areas are not accessible to host overwrite and were not verified.")
		}
	} else {
		if !strings.Contains(lower, "remapped") || !strings.Contains(lower, "host-protected") {
			lines = append(lines, "Remapped sectors and host-protected areas are not accessible to the tool and were not verified.")
		}
	}

	return lines
}

func splitSentences(s string) []string {
	parts := strings.Split(s, ". ")
	out := make([]string, 0, len(parts))
	for i, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		if i < len(parts)-1 && !strings.HasSuffix(trimmed, ".") {
			trimmed += "."
		}
		out = append(out, trimmed)
	}
	if len(out) == 0 {
		return []string{s}
	}
	return out
}

func normalizeOutcome(o wipeengine.WipeOutcome) string {
	switch o {
	case wipeengine.OutcomeCompleted:
		return "COMPLETED"
	case wipeengine.OutcomeFailed:
		return "FAILED"
	case wipeengine.OutcomeInconclusive:
		return "INCONCLUSIVE"
	default:
		return "INCONCLUSIVE"
	}
}

func formatPassStatus(p wipeengine.PassStatus, skipVerify bool) string {
	pattern := strings.TrimSpace(p.Pattern)
	if pattern == "crypto/rand" {
		pattern = "Random (crypto/rand)"
	} else if pattern == "" {
		pattern = "Unspecified pattern"
	}

	if skipVerify {
		switch strings.ToLower(strings.TrimSpace(p.State)) {
		case "completed":
			return fmt.Sprintf("%s, written + flushed (%s bytes), read-back skipped",
				pattern, formatUintComma(p.BytesWritten))
		case "failed":
			return fmt.Sprintf("%s, failed (written %s bytes, read-back skipped)",
				pattern, formatUintComma(p.BytesWritten))
		case "inconclusive":
			return fmt.Sprintf("%s, stopped / inconclusive (written %s bytes, read-back skipped)",
				pattern, formatUintComma(p.BytesWritten))
		case "pending":
			return fmt.Sprintf("%s, not started (pending)", pattern)
		default:
			state := valueOrDefault(p.State, "unknown")
			return fmt.Sprintf("%s, %s (written %s bytes, read-back skipped)",
				pattern, state, formatUintComma(p.BytesWritten))
		}
	}

	switch strings.ToLower(strings.TrimSpace(p.State)) {
	case "completed":
		return fmt.Sprintf("%s, written + verified (%s bytes), %s mismatches",
			pattern, formatUintComma(p.BytesVerified), formatUintComma(p.Mismatches))
	case "failed":
		return fmt.Sprintf("%s, failed (written %s bytes, verified %s bytes, %s mismatches)",
			pattern, formatUintComma(p.BytesWritten), formatUintComma(p.BytesVerified), formatUintComma(p.Mismatches))
	case "inconclusive":
		return fmt.Sprintf("%s, stopped / inconclusive (written %s bytes, verified %s bytes)",
			pattern, formatUintComma(p.BytesWritten), formatUintComma(p.BytesVerified))
	case "pending":
		return fmt.Sprintf("%s, not started (pending)", pattern)
	default:
		state := valueOrDefault(p.State, "unknown")
		return fmt.Sprintf("%s, %s (written %s bytes, verified %s bytes, %s mismatches)",
			pattern, state, formatUintComma(p.BytesWritten), formatUintComma(p.BytesVerified), formatUintComma(p.Mismatches))
	}
}

func formatProgress(res wipeengine.WipeResult, outcome string) string {
	if outcome == "COMPLETED" {
		if res.Method == wipeengine.MethodNativeSanitize {
			return "100% (device-native sanitize completed)"
		}
		if len(res.Passes) > 0 {
			return fmt.Sprintf("100%% (%d of %d passes)", len(res.Passes), len(res.Passes))
		}
		return "100%"
	}

	pct := res.ProgressPercent
	if pct < 0 {
		pct = 0
	} else if pct > 100 {
		pct = 100
	}

	if res.Method == wipeengine.MethodNativeSanitize {
		return fmt.Sprintf("%.1f%% (device-native sanitize %s)", pct, strings.ToLower(outcome))
	}
	if len(res.Passes) > 0 {
		completed := 0
		for _, p := range res.Passes {
			if strings.EqualFold(strings.TrimSpace(p.State), "completed") {
				completed++
			}
		}
		return fmt.Sprintf("%.1f%% (%d of %d passes completed)", pct, completed, len(res.Passes))
	}
	return fmt.Sprintf("%.1f%%", pct)
}

func formatBusMedia(drive discovery.DriveInfo) string {
	bus := valueOrDefault(string(drive.Identity.Bus), "Unknown")
	location := "internal"
	if drive.IsRemovable || drive.Identity.Media == discovery.MediaRemovableFlash {
		location = "removable"
	} else if drive.IsUSB || drive.Identity.Bus == discovery.BusUSB {
		location = "external"
	}
	if drive.IsUSB && drive.Identity.Bus != "" && drive.Identity.Bus != discovery.BusUSB {
		bus = fmt.Sprintf("USB (%s)", bus)
	}
	if bridge := strings.TrimSpace(drive.USBBridge); bridge != "" {
		bus = fmt.Sprintf("%s [%s]", bus, bridge)
	}
	media := valueOrDefault(string(drive.Identity.Media), "Unknown")
	return fmt.Sprintf("%s, %s / %s", bus, location, media)
}

func formatDefaultSanitizeDetail(method discovery.SanitizeMethod) string {
	switch method {
	case discovery.SanitizeBlockErase:
		return "IOCTL_STORAGE_REINITIALIZE_MEDIA (NVMe Block Erase)"
	case discovery.SanitizeCryptoErase:
		return "IOCTL_STORAGE_REINITIALIZE_MEDIA (NVMe Crypto Erase)"
	case discovery.SanitizeDefault:
		return "IOCTL_STORAGE_REINITIALIZE_MEDIA (NVMe Default Sanitize)"
	case discovery.SanitizeSATADefault:
		return "IOCTL_STORAGE_REINITIALIZE_MEDIA (SATA SSD, NULL input buffer)"
	default:
		return "IOCTL_STORAGE_REINITIALIZE_MEDIA"
	}
}

func formatHost(host platform.HostStatus) string {
	osName := valueOrDefault(host.OSName, "Unknown OS")
	arch := strings.TrimSpace(host.Arch)
	if strings.EqualFold(arch, "amd64") {
		arch = "x64"
	} else if arch == "" {
		arch = "unknown arch"
	}

	cpu := "unknown CPU"
	if host.IsAMD {
		cpu = "AMD"
	} else if vendor := strings.TrimSpace(host.CPUVendor); vendor != "" {
		cpu = vendor
	}

	base := fmt.Sprintf("%s %s, %s", osName, arch, cpu)

	var notes []string
	if w := strings.TrimSpace(host.Warning); w != "" {
		notes = append(notes, w)
	} else if !host.IsAMD {
		notes = append(notes, "non-AMD host")
	}
	if b := strings.TrimSpace(host.BlockReason); b != "" {
		notes = append(notes, b)
	}
	if len(notes) > 0 {
		return fmt.Sprintf("%s (%s)", base, strings.Join(notes, "; "))
	}
	return base
}

func formatTimestamp(t time.Time) string {
	if t.IsZero() {
		return "Unavailable"
	}
	return t.Format("2006-01-02 15:04:05")
}

func formatDuration(d time.Duration) string {
	if d < time.Second {
		ms := d.Milliseconds()
		if ms <= 0 {
			return "0s"
		}
		return fmt.Sprintf("%dms", ms)
	}
	totalSec := int64(d.Round(time.Second) / time.Second)
	hours := totalSec / 3600
	mins := (totalSec % 3600) / 60
	secs := totalSec % 60
	if hours > 0 {
		return fmt.Sprintf("%dh %dm %ds", hours, mins, secs)
	}
	if mins > 0 {
		return fmt.Sprintf("%dm %ds", mins, secs)
	}
	return fmt.Sprintf("%ds", secs)
}

func formatCapacity(bytes uint64) string {
	return fmt.Sprintf("%s bytes (%s)", formatUintComma(bytes), formatHumanSize(bytes))
}

func formatHumanSize(bytes uint64) string {
	type unitDef struct {
		threshold float64
		suffix    string
	}
	units := []unitDef{
		{1e12, "TB"},
		{1e9, "GB"},
		{1e6, "MB"},
		{1e3, "KB"},
	}
	for _, u := range units {
		if float64(bytes) >= u.threshold {
			val := float64(bytes) / u.threshold
			formatted := strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", val), "0"), ".")
			return formatted + " " + u.suffix
		}
	}
	return fmt.Sprintf("%d B", bytes)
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

func renderPlainText(rows []ReportRow) string {
	keyWidth := 18
	for _, r := range rows {
		if len(r.Key) > keyWidth {
			keyWidth = len(r.Key)
		}
	}

	var b strings.Builder
	for _, r := range rows {
		if r.Key == "" {
			b.WriteString(strings.Repeat(" ", keyWidth+2))
		} else {
			fmt.Fprintf(&b, "%-*s  ", keyWidth, r.Key)
		}
		b.WriteString(r.Value)
		b.WriteString("\r\n")
	}
	return b.String()
}

func sanitizeLineValue(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func valueOrDefault(s, fallback string) string {
	if trimmed := strings.TrimSpace(s); trimmed != "" {
		return trimmed
	}
	return fallback
}

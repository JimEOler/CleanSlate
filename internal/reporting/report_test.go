package reporting

import (
	"strings"
	"testing"
	"time"

	"cleanslate/internal/discovery"
	"cleanslate/internal/platform"
	"cleanslate/internal/wipeengine"
)

func TestDefaultFilename(t *testing.T) {
	loc := time.FixedZone("EST", -5*3600)
	ts := time.Date(2026, 11, 28, 4, 52, 7, 0, loc)

	got := DefaultFilename(ts)
	want := "cleanslate-20261128-045207.txt"
	if got != want {
		t.Fatalf("DefaultFilename(%v) = %q, want %q", ts, got, want)
	}
}

func TestBuildReport_CompletedLevel2ContainsRequiredFieldsAndDisclaimers(t *testing.T) {
	loc := time.FixedZone("EST", -5*3600)
	started := time.Date(2026, 11, 26, 9, 14, 22, 0, loc)
	ended := time.Date(2026, 11, 28, 4, 52, 7, 0, loc)

	drive := discovery.DriveInfo{
		DiskNumber: 1,
		DevicePath: `\\.\PHYSICALDRIVE1`,
		Identity: discovery.StableIdentity{
			Model:         "WDC WD40EFRX-68N32N0",
			Serial:        "WD-WCC7K4XJ2L9P",
			UniqueID:      "naa.50014ee20d1a2b3c",
			CapacityBytes: 4000787030016,
			Bus:           discovery.BusSATA,
			Media:         discovery.MediaHDD,
		},
		LogicalSectorBytes: 512,
		Eligibility:        discovery.EligibleOverwrite,
	}

	res := wipeengine.WipeResult{
		Method:    wipeengine.MethodLevel2,
		Outcome:   wipeengine.OutcomeCompleted,
		StartedAt: started,
		EndedAt:   ended,
		Passes: []wipeengine.PassStatus{
			{
				Index:         1,
				Name:          "Pass 1",
				Pattern:       "0x00",
				State:         "completed",
				BytesWritten:  4000787030016,
				BytesVerified: 4000787030016,
				Mismatches:    0,
				Duration:      14*time.Hour + 31*time.Minute + 8*time.Second,
			},
			{
				Index:         2,
				Name:          "Pass 2",
				Pattern:       "0xFF",
				State:         "completed",
				BytesWritten:  4000787030016,
				BytesVerified: 4000787030016,
				Mismatches:    0,
				Duration:      14*time.Hour + 33*time.Minute + 12*time.Second,
			},
			{
				Index:         3,
				Name:          "Pass 3",
				Pattern:       "crypto/rand",
				State:         "completed",
				BytesWritten:  4000787030016,
				BytesVerified: 4000787030016,
				Mismatches:    0,
				Duration:      14*time.Hour + 33*time.Minute + 25*time.Second,
			},
		},
		ProgressPercent:   100,
		VerificationScope: "Host-addressable area, LBA 0 to 7,814,037,167. Remapped sectors and host-protected areas are not accessible to the tool and were not verified.",
	}

	host := platform.EvaluateHost(26100, "amd64", "AuthenticAMD")
	report := BuildReport(drive, res, host, "Clean Slate 1.0.0", ended)

	if report.Filename != "cleanslate-20261128-045207.txt" {
		t.Fatalf("Filename = %q, want %q", report.Filename, "cleanslate-20261128-045207.txt")
	}
	if report.Outcome != "COMPLETED" {
		t.Fatalf("Outcome = %q, want %q", report.Outcome, "COMPLETED")
	}
	if len(report.Rows) == 0 {
		t.Fatal("Rows must not be empty")
	}

	assertStrictCRLF(t, report.PlainText)

	requiredSubstrings := []string{
		"COMPLETED",
		"2026-11-28 04:52:07 -05:00",
		"WDC WD40EFRX-68N32N0",
		"WD-WCC7K4XJ2L9P",
		"naa.50014ee20d1a2b3c",
		"4,000,787,030,016 bytes",
		"4 TB",
		"SATA, internal / HDD",
		`\\.\PHYSICALDRIVE1`,
		"Level 2",
		"legacy three-pass overwrite profile",
		"not a DoD certification",
		"not required by current NIST guidance",
		"0x00",
		"0xFF",
		"crypto/rand",
		"0 mismatches",
		"2026-11-26 09:14:22",
		"2026-11-28 04:52:07",
		"43h 37m 45s",
		"100%",
		"None",
		"LBA 0 to 7,814,037,167",
		"Remapped sectors and host-protected areas",
		"Windows 11 x64, AMD",
		"Clean Slate 1.0.0",
	}
	for _, want := range requiredSubstrings {
		if !strings.Contains(report.PlainText, want) {
			t.Errorf("PlainText missing %q\n---\n%s", want, report.PlainText)
		}
	}

	assertRowValue(t, report.Rows, "Outcome", "COMPLETED")
	assertRowValue(t, report.Rows, "Target model", "WDC WD40EFRX-68N32N0")
	assertRowValue(t, report.Rows, "Serial", "WD-WCC7K4XJ2L9P")
	assertRowValue(t, report.Rows, "Unique ID", "naa.50014ee20d1a2b3c")
	assertRowValue(t, report.Rows, "Host", "Windows 11 x64, AMD")
	assertRowValue(t, report.Rows, "Tool version", "Clean Slate 1.0.0")
	assertRowPresent(t, report.Rows, "Ended")
	assertRowAbsent(t, report.Rows, "Stopped")

	// When UniqueID matches Serial (case-insensitive), Unique ID row is omitted.
	driveSameID := drive
	driveSameID.Identity.UniqueID = "wd-wcc7k4xj2l9p"
	reportSameID := BuildReport(driveSameID, res, host, "Clean Slate 1.0.0", ended)
	assertRowAbsent(t, reportSameID.Rows, "Unique ID")
}

func TestBuildReport_FailedAndInconclusiveAndNativeSanitize(t *testing.T) {
	loc := time.FixedZone("EST", -5*3600)
	started := time.Date(2026, 11, 28, 4, 0, 0, 0, loc)
	stopped := time.Date(2026, 11, 28, 4, 12, 30, 0, loc)

	t.Run("failed_overwrite_records_location_and_mismatch", func(t *testing.T) {
		drive := discovery.DriveInfo{
			DiskNumber: 2,
			DevicePath: `\\.\PHYSICALDRIVE2`,
			Identity: discovery.StableIdentity{
				Model:         "ST2000DM008",
				Serial:        "ZFL12345",
				CapacityBytes: 16 * 1024 * 1024,
				Bus:           discovery.BusSATA,
				Media:         discovery.MediaHDD,
			},
			LogicalSectorBytes: 512,
			Eligibility:        discovery.EligibleOverwrite,
		}

		failOffset := uint64(1048576)
		failLBA := uint64(2048)
		failChunk := uint64(1)
		res := wipeengine.WipeResult{
			Method:    wipeengine.MethodLevel1,
			Outcome:   wipeengine.OutcomeFailed,
			StartedAt: started,
			EndedAt:   stopped,
			Passes: []wipeengine.PassStatus{
				{
					Index:         1,
					Name:          "Pass 1",
					Pattern:       "0x00",
					State:         "failed",
					BytesWritten:  2097152,
					BytesVerified: 1048576,
					Mismatches:    4,
					Duration:      12*time.Minute + 30*time.Second,
				},
			},
			Mismatches:         4,
			FailedOffset:       &failOffset,
			FailedLBA:          &failLBA,
			FailedChunk:        &failChunk,
			LastVerifiedOffset: 1048576,
			ProgressPercent:    6.25,
			ErrMessage:         "read-back mismatch at offset 1,048,576 (LBA 2,048, chunk 1): 4 mismatched byte(s)",
			VerificationScope:  "Host-addressable area, LBA 0 to 32,767. Remapped sectors and host-protected areas are not accessible to the tool and were not verified.",
		}

		host := platform.EvaluateHost(26100, "amd64", "AuthenticAMD")
		report := BuildReport(drive, res, host, "", stopped)

		if report.Outcome != "FAILED" {
			t.Fatalf("Outcome = %q, want %q", report.Outcome, "FAILED")
		}
		assertStrictCRLF(t, report.PlainText)
		assertRowPresent(t, report.Rows, "Stopped")
		assertRowAbsent(t, report.Rows, "Ended")
		assertRowValue(t, report.Rows, "Tool version", "Clean Slate 1.0.0")

		for _, want := range []string{
			"FAILED",
			"Stopped",
			"1,048,576",
			"2,048",
			"chunk 1",
			"4 mismatched byte(s)",
			"Level 1",
		} {
			if !strings.Contains(report.PlainText, want) {
				t.Errorf("FAILED report missing %q\n---\n%s", want, report.PlainText)
			}
		}
		if strings.Contains(report.PlainText, "not a DoD certification") {
			t.Errorf("Level 1 report should not include Level 2 three-pass disclaimer")
		}
	})

	t.Run("inconclusive_overwrite_records_last_verified_and_disconnect", func(t *testing.T) {
		drive := discovery.DriveInfo{
			DiskNumber: 3,
			DevicePath: `\\.\PHYSICALDRIVE3`,
			Identity: discovery.StableIdentity{
				Model:         "WD Elements 25A3",
				Serial:        "WXA1A29F45",
				CapacityBytes: 8 * 1024 * 1024,
				Bus:           discovery.BusUSB,
				Media:         discovery.MediaHDD,
			},
			IsUSB:              true,
			USBBridge:          "ASMedia ASM1153E",
			LogicalSectorBytes: 512,
			Eligibility:        discovery.EligibleOverwrite,
		}

		res := wipeengine.WipeResult{
			Method:    wipeengine.MethodLevel1,
			Outcome:   wipeengine.OutcomeInconclusive,
			StartedAt: started,
			EndedAt:   stopped,
			Passes: []wipeengine.PassStatus{
				{
					Index:         1,
					Name:          "Pass 1",
					Pattern:       "0x00",
					State:         "inconclusive",
					BytesWritten:  5242880,
					BytesVerified: 4194304,
					Duration:      12*time.Minute + 30*time.Second,
				},
			},
			LastVerifiedOffset: 4194304,
			ProgressPercent:    50.0,
			ErrMessage:         "device disconnected during flush",
			VerificationScope:  "Host-addressable area, LBA 0 to 16,383. Remapped sectors and host-protected areas are not accessible to the tool and were not verified.",
		}

		host := platform.EvaluateHost(26100, "amd64", "AuthenticAMD")
		report := BuildReport(drive, res, host, "Clean Slate 1.0.0", stopped)

		if report.Outcome != "INCONCLUSIVE" {
			t.Fatalf("Outcome = %q, want %q", report.Outcome, "INCONCLUSIVE")
		}
		assertStrictCRLF(t, report.PlainText)
		assertRowPresent(t, report.Rows, "Stopped")
		assertRowAbsent(t, report.Rows, "Ended")

		for _, want := range []string{
			"INCONCLUSIVE",
			"Stopped",
			"4,194,304 bytes",
			"device disconnected during flush",
			"external / HDD",
		} {
			if !strings.Contains(report.PlainText, want) {
				t.Errorf("INCONCLUSIVE report missing %q\n---\n%s", want, report.PlainText)
			}
		}
	})

	t.Run("native_sanitize_and_non_amd_host", func(t *testing.T) {
		drive := discovery.DriveInfo{
			DiskNumber: 4,
			DevicePath: `\\.\PHYSICALDRIVE4`,
			Identity: discovery.StableIdentity{
				Model:         "Samsung SSD 990 PRO 2TB",
				Serial:        "S6Z2NJ0T123456",
				UniqueID:      "eui.002538B431001234",
				CapacityBytes: 2000398934016,
				Bus:           discovery.BusNVMe,
				Media:         discovery.MediaNVMe,
			},
			LogicalSectorBytes:      512,
			NativeSanitizeSupported: true,
			NativeSanitizeMethod:    discovery.SanitizeBlockErase,
			Eligibility:             discovery.EligibleNativeSanitize,
		}

		res := wipeengine.WipeResult{
			Method:         wipeengine.MethodNativeSanitize,
			Outcome:        wipeengine.OutcomeCompleted,
			StartedAt:      started,
			EndedAt:        stopped,
			SanitizeDetail: "IOCTL_STORAGE_REINITIALIZE_MEDIA (NVMe Block Erase, TimeoutInSeconds=3600, DisallowUnrestrictedSanitizeExit=false)",
			Passes: []wipeengine.PassStatus{
				{
					Index:    1,
					Name:     "Device-native sanitize",
					Pattern:  "NVMe Block Erase",
					State:    "completed",
					Duration: 12*time.Minute + 30*time.Second,
				},
			},
			ProgressPercent:   100,
			VerificationScope: "Windows IOCTL_STORAGE_REINITIALIZE_MEDIA completed without error; firmware executed device-native sanitize. Microsoft notes IOCTL_STORAGE_REINITIALIZE_MEDIA does not guarantee data unrecoverability across all areas of the media.",
		}

		host := platform.EvaluateHost(26100, "amd64", "GenuineIntel")
		report := BuildReport(drive, res, host, "Clean Slate 1.0.0", stopped)

		if report.Outcome != "COMPLETED" {
			t.Fatalf("Outcome = %q, want %q", report.Outcome, "COMPLETED")
		}
		assertStrictCRLF(t, report.PlainText)
		assertRowPresent(t, report.Rows, "Sanitize detail")
		assertRowPresent(t, report.Rows, "Ended")

		for _, want := range []string{
			"IOCTL_STORAGE_REINITIALIZE_MEDIA",
			"NVMe Block Erase",
			"Microsoft notes IOCTL_STORAGE_REINITIALIZE_MEDIA does not guarantee data unrecoverability across all areas of the media",
			"Windows 11 x64, GenuineIntel",
			"Non-AMD processor detected (GenuineIntel)",
		} {
			if !strings.Contains(report.PlainText, want) {
				t.Errorf("Native sanitize / non-AMD report missing %q\n---\n%s", want, report.PlainText)
			}
		}
	})

	t.Run("native_sanitize_failed_with_fallback_detail_and_scope", func(t *testing.T) {
		drive := discovery.DriveInfo{
			DiskNumber: 5,
			DevicePath: `\\.\PHYSICALDRIVE5`,
			Identity: discovery.StableIdentity{
				Model:         "Crucial MX500",
				Serial:        "2145E5E01234",
				CapacityBytes: 500107862016,
				Bus:           discovery.BusSATA,
				Media:         discovery.MediaSSD,
			},
			LogicalSectorBytes:      512,
			NativeSanitizeSupported: true,
			NativeSanitizeMethod:    discovery.SanitizeSATADefault,
			Eligibility:             discovery.EligibleNativeSanitize,
		}

		res := wipeengine.WipeResult{
			Method:     wipeengine.MethodNativeSanitize,
			Outcome:    wipeengine.OutcomeFailed,
			StartedAt:  started,
			EndedAt:    stopped,
			ErrMessage: "ERROR_NOT_SUPPORTED",
		}

		host := platform.EvaluateHost(26100, "amd64", "AuthenticAMD")
		report := BuildReport(drive, res, host, "Clean Slate 1.0.0", stopped)

		if report.Outcome != "FAILED" {
			t.Fatalf("Outcome = %q, want %q", report.Outcome, "FAILED")
		}
		assertStrictCRLF(t, report.PlainText)
		assertRowPresent(t, report.Rows, "Stopped")
		assertRowPresent(t, report.Rows, "Sanitize detail")

		for _, want := range []string{
			"IOCTL_STORAGE_REINITIALIZE_MEDIA (SATA SSD, NULL input buffer)",
			"Microsoft does not guarantee data unrecoverability across all areas of the media",
			"ERROR_NOT_SUPPORTED",
		} {
			if !strings.Contains(report.PlainText, want) {
				t.Errorf("Failed native sanitize report missing %q\n---\n%s", want, report.PlainText)
			}
		}
	})

	t.Run("partial_level2_reports_completed_pass_count_accurately", func(t *testing.T) {
		drive := discovery.DriveInfo{
			DiskNumber: 6,
			DevicePath: `\\.\PHYSICALDRIVE6`,
			Identity: discovery.StableIdentity{
				Model:         "WDC WD40EFRX",
				Serial:        "WD-PARTIAL-6",
				CapacityBytes: 3 * 1048576,
				Bus:           discovery.BusSATA,
				Media:         discovery.MediaHDD,
			},
			LogicalSectorBytes: 512,
			Eligibility:        discovery.EligibleOverwrite,
		}
		host := platform.EvaluateHost(26100, "amd64", "AuthenticAMD")

		resZero := wipeengine.WipeResult{
			Method:          wipeengine.MethodLevel2,
			Outcome:         wipeengine.OutcomeInconclusive,
			StartedAt:       started,
			EndedAt:         stopped,
			ProgressPercent: 12.5,
			Passes: []wipeengine.PassStatus{
				{Index: 1, Name: "Pass 1", Pattern: "0x00", State: "inconclusive"},
				{Index: 2, Name: "Pass 2", Pattern: "0xFF", State: "pending"},
				{Index: 3, Name: "Pass 3", Pattern: "crypto/rand", State: "pending"},
			},
		}
		repZero := BuildReport(drive, resZero, host, "Clean Slate 1.0.0", stopped)
		assertRowValue(t, repZero.Rows, "Progress reached", "12.5% (0 of 3 passes completed)")

		resOne := resZero
		resOne.ProgressPercent = 45.0
		resOne.Passes = []wipeengine.PassStatus{
			{Index: 1, Name: "Pass 1", Pattern: "0x00", State: "completed"},
			{Index: 2, Name: "Pass 2", Pattern: "0xFF", State: "failed"},
			{Index: 3, Name: "Pass 3", Pattern: "crypto/rand", State: "pending"},
		}
		resOne.Outcome = wipeengine.OutcomeFailed
		repOne := BuildReport(drive, resOne, host, "Clean Slate 1.0.0", stopped)
		assertRowValue(t, repOne.Rows, "Progress reached", "45.0% (1 of 3 passes completed)")
	})

	t.Run("removable_usb_flash_formats_bus_media_and_preserves_wear_leveling_scope", func(t *testing.T) {
		drive := discovery.DriveInfo{
			DiskNumber: 1,
			DevicePath: `\\.\PHYSICALDRIVE1`,
			Identity: discovery.StableIdentity{
				Model:         "Generic Physical Disk",
				Serial:        "047902743090",
				UniqueID:      `USBSTOR\DISK&VEN_&PROD_&REV_PMAP\0707395F1B7F4924&0:YellowBox`,
				CapacityBytes: 8011120640,
				Bus:           discovery.BusUSB,
				Media:         discovery.MediaRemovableFlash,
			},
			IsUSB:              true,
			IsRemovable:        true,
			LogicalSectorBytes: 512,
			Eligibility:        discovery.EligibleOverwrite,
		}
		res := wipeengine.WipeResult{
			Method:    wipeengine.MethodLevel1,
			Outcome:   wipeengine.OutcomeCompleted,
			StartedAt: started,
			EndedAt:   stopped,
			Passes: []wipeengine.PassStatus{
				{
					Index:         1,
					Name:          "Pass 1",
					Pattern:       "0x00",
					State:         "completed",
					BytesWritten:  8011120640,
					BytesVerified: 8011120640,
					Mismatches:    0,
					Duration:      2 * time.Minute,
				},
			},
			ProgressPercent:   100,
			VerificationScope: "Host-addressable area, LBA 0 to 15,646,719. Removable flash wear leveling, spare blocks, and remapped areas are not accessible to host overwrite and were not verified.",
		}
		host := platform.EvaluateHost(26100, "amd64", "AuthenticAMD")
		report := BuildReport(drive, res, host, "Clean Slate 1.0.0", stopped)

		assertRowValue(t, report.Rows, "Bus / media", "USB, removable / Removable Flash")
		if !strings.Contains(report.PlainText, "Host-addressable area, LBA 0 to 15,646,719.") {
			t.Errorf("missing LBA range in PlainText:\n%s", report.PlainText)
		}
		if !strings.Contains(report.PlainText, "Removable flash wear leveling, spare blocks, and remapped areas are not accessible to host overwrite and were not verified.") {
			t.Errorf("missing removable flash wear-leveling caveat in PlainText:\n%s", report.PlainText)
		}
		if strings.Contains(report.PlainText, "host-protected areas") {
			t.Errorf("removable flash report must not append HDD host-protected areas sentence:\n%s", report.PlainText)
		}
	})

	t.Run("fast_wipe_records_skipped_read_back_honestly", func(t *testing.T) {
		drive := discovery.DriveInfo{
			DiskNumber: 1,
			DevicePath: `\\.\PHYSICALDRIVE1`,
			Identity: discovery.StableIdentity{
				Model:         "Generic Physical Disk",
				Serial:        "047902743090",
				CapacityBytes: 8011120640,
				Bus:           discovery.BusUSB,
				Media:         discovery.MediaRemovableFlash,
			},
			IsUSB:              true,
			IsRemovable:        true,
			LogicalSectorBytes: 512,
			Eligibility:        discovery.EligibleOverwrite,
		}
		res := wipeengine.WipeResult{
			Method:    wipeengine.MethodFast,
			Outcome:   wipeengine.OutcomeCompleted,
			StartedAt: started,
			EndedAt:   stopped,
			Passes: []wipeengine.PassStatus{
				{
					Index:         1,
					Name:          "Pass 1",
					Pattern:       "0x00",
					State:         "completed",
					BytesWritten:  8011120640,
					BytesVerified: 0,
					Duration:      45 * time.Second,
				},
			},
			ProgressPercent:   100,
			VerificationScope: "No read-back verification was performed. One pass of 0x00 was written and flushed across the host-addressable area, LBA 0 to 15,646,719. Removable flash wear leveling, spare blocks, and remapped areas are not accessible to host overwrite.",
		}
		host := platform.EvaluateHost(26100, "amd64", "AuthenticAMD")
		report := BuildReport(drive, res, host, "Clean Slate 1.0.0", stopped)

		assertRowValue(t, report.Rows, "Method", "Fast wipe, single-pass zero overwrite (0x00, no read-back)")
		assertRowValue(t, report.Rows, "Pass 1", "0x00, written + flushed (8,011,120,640 bytes), read-back skipped")
		if !strings.Contains(report.PlainText, "No read-back verification was performed.") {
			t.Errorf("missing no-read-back verification scope in PlainText:\n%s", report.PlainText)
		}
	})
}

func assertStrictCRLF(t *testing.T, text string) {
	t.Helper()
	if !strings.Contains(text, "\r\n") {
		t.Fatalf("PlainText does not contain CRLF line endings")
	}
	stripped := strings.ReplaceAll(text, "\r\n", "")
	if strings.ContainsAny(stripped, "\r\n") {
		t.Fatalf("PlainText contains bare CR or LF outside CRLF pairs")
	}
}

func assertRowPresent(t *testing.T, rows []ReportRow, key string) {
	t.Helper()
	for _, r := range rows {
		if r.Key == key {
			return
		}
	}
	t.Errorf("expected row with key %q, not found", key)
}

func assertRowAbsent(t *testing.T, rows []ReportRow, key string) {
	t.Helper()
	for _, r := range rows {
		if r.Key == key {
			t.Errorf("did not expect row with key %q (got value %q)", key, r.Value)
			return
		}
	}
}

func assertRowValue(t *testing.T, rows []ReportRow, key, want string) {
	t.Helper()
	for _, r := range rows {
		if r.Key == key {
			if r.Value != want {
				t.Errorf("row[%q] = %q, want %q", key, r.Value, want)
			}
			return
		}
	}
	t.Errorf("row[%q] not found", key)
}

package discovery

import (
	"encoding/binary"
	"strings"
	"testing"
)

func boolPtr(v bool) *bool       { return &v }
func uint16Ptr(v uint16) *uint16 { return &v }
func uint32Ptr(v uint32) *uint32 { return &v }

func TestBuildDriveInfo_InternalSATAHDD(t *testing.T) {
	probe := RawDiskProbe{
		DiskNumber:          1,
		DevicePath:          `\\.\PHYSICALDRIVE1`,
		Model:               "  WDC WD2003FZEX-00SRLA0  ",
		WMISerial:           "WD-WMC123456789",
		IOCTLSerial:         "  WD-WMC123456789 ",
		UniqueID:            "naa.50014EE265432100",
		WMICapacityBytes:    2000398934016,
		IOCTLCapacityBytes:  2000398934016,
		LogicalSectorBytes:  512,
		PhysicalSectorBytes: 4096,
		Bus:                 BusSATA,
		WMIMediaType:        3,
		SpindleSpeed:        7200,
	}

	got := BuildDriveInfo(probe)

	if got.Identity.Media != MediaHDD {
		t.Fatalf("Identity.Media = %q, want %q", got.Identity.Media, MediaHDD)
	}
	if got.Identity.Bus != BusSATA {
		t.Fatalf("Identity.Bus = %q, want %q", got.Identity.Bus, BusSATA)
	}
	if got.Identity.Model != "WDC WD2003FZEX-00SRLA0" {
		t.Fatalf("Identity.Model = %q, want trimmed model", got.Identity.Model)
	}
	if got.Identity.DisplaySerial() != "WD-WMC123456789" {
		t.Fatalf("DisplaySerial() = %q, want %q", got.Identity.DisplaySerial(), "WD-WMC123456789")
	}
	if got.Eligibility != EligibleOverwrite {
		t.Fatalf("Eligibility = %q, want %q (block reasons: %v)", got.Eligibility, EligibleOverwrite, got.BlockReasons)
	}
	if got.SpindleRPM != 7200 {
		t.Fatalf("SpindleRPM = %d, want 7200", got.SpindleRPM)
	}
	if got.NativeSanitizeSupported {
		t.Fatalf("NativeSanitizeSupported = true on HDD, want false")
	}
	if got.IsUSB || got.USBBridge != "" {
		t.Fatalf("unexpected USB metadata: IsUSB=%v USBBridge=%q", got.IsUSB, got.USBBridge)
	}
	if len(got.BlockReasons) != 0 {
		t.Fatalf("BlockReasons = %v, want empty", got.BlockReasons)
	}
	if got.StatusLabel == "" {
		t.Fatalf("StatusLabel should not be empty")
	}
}

func TestBuildDriveInfo_USBSSDWithSeekPenaltyTrueStaysBlockedWhenWord217Missing(t *testing.T) {
	probe := RawDiskProbe{
		DiskNumber:          2,
		DevicePath:          `\\.\PHYSICALDRIVE2`,
		Model:               "Generic USB SSD Bridge",
		WMISerial:           "USBSSD-0001",
		IOCTLSerial:         "USBSSD-0001",
		WMICapacityBytes:    500107862016,
		IOCTLCapacityBytes:  500107862016,
		LogicalSectorBytes:  512,
		PhysicalSectorBytes: 512,
		Bus:                 BusUSB,
		WMIMediaType:        0, // Unspecified — common on USB bridges
		IncursSeekPenalty:   boolPtr(true),
		ATAWord217:          nil,
		PnPDeviceID:         `USB\VID_0BDA&PID_9210\0123456789`,
	}

	got := BuildDriveInfo(probe)

	if got.Identity.Media != MediaUnknown {
		t.Fatalf("Identity.Media = %q, want %q (must never classify HDD from IncursSeekPenalty on USB)", got.Identity.Media, MediaUnknown)
	}
	if got.Eligibility != Blocked {
		t.Fatalf("Eligibility = %q, want %q", got.Eligibility, Blocked)
	}
	if !got.IsUSB {
		t.Fatalf("IsUSB = false, want true")
	}
	if got.USBBridge != "0BDA:9210" {
		t.Fatalf("USBBridge = %q, want %q", got.USBBridge, "0BDA:9210")
	}
	if len(got.BlockReasons) == 0 {
		t.Fatalf("expected non-empty BlockReasons for MediaUnknown")
	}

	// ATA Word 217 == 0x0000 (not reported) must also remain MediaUnknown & Blocked.
	probe.ATAWord217 = uint16Ptr(0x0000)
	gotZero := BuildDriveInfo(probe)
	if gotZero.Identity.Media != MediaUnknown || gotZero.Eligibility != Blocked {
		t.Fatalf("ATAWord217=0x0000 got Media=%q Eligibility=%q, want Unknown/Blocked", gotZero.Identity.Media, gotZero.Eligibility)
	}

	// ATA Word 217 == 0x0001 confirms MediaSSD (and remains Blocked unless Word 59 bit 12 confirms native sanitize).
	probe.ATAWord217 = uint16Ptr(0x0001)
	gotSSD := BuildDriveInfo(probe)
	if gotSSD.Identity.Media != MediaSSD {
		t.Fatalf("ATAWord217=0x0001 got Media=%q, want %q", gotSSD.Identity.Media, MediaSSD)
	}
	if gotSSD.Eligibility != Blocked {
		t.Fatalf("USB SSD without Word59 sanitize bit got Eligibility=%q, want %q", gotSSD.Eligibility, Blocked)
	}
}

func TestBuildDriveInfo_USBSATAHDDConfirmedByATAWord217RPM(t *testing.T) {
	probe := RawDiskProbe{
		DiskNumber:          3,
		DevicePath:          `\\.\PHYSICALDRIVE3`,
		Model:               "ST1000LM035-1RK172",
		WMISerial:           "WL10ABCD",
		IOCTLSerial:         "WL10ABCD",
		WMICapacityBytes:    1000204886016,
		IOCTLCapacityBytes:  1000204886016,
		LogicalSectorBytes:  512,
		PhysicalSectorBytes: 4096,
		Bus:                 BusUSB,
		WMIMediaType:        0,
		IncursSeekPenalty:   boolPtr(true),
		ATAWord217:          uint16Ptr(5400),
		PnPDeviceID:         `USB\VID_152D&PID_0583\000000001234`,
	}

	got := BuildDriveInfo(probe)

	if got.Identity.Media != MediaHDD {
		t.Fatalf("Identity.Media = %q, want %q", got.Identity.Media, MediaHDD)
	}
	if got.SpindleRPM != 5400 {
		t.Fatalf("SpindleRPM = %d, want 5400", got.SpindleRPM)
	}
	if !got.IsUSB {
		t.Fatalf("IsUSB = false, want true")
	}
	if got.USBBridge != "152D:0583" {
		t.Fatalf("USBBridge = %q, want %q", got.USBBridge, "152D:0583")
	}
	if got.Eligibility != EligibleOverwrite {
		t.Fatalf("Eligibility = %q, want %q (block reasons: %v)", got.Eligibility, EligibleOverwrite, got.BlockReasons)
	}
}

func TestBuildDriveInfo_WhitespaceOnlySerialAndEmptyUniqueIDBlocked(t *testing.T) {
	probe := RawDiskProbe{
		DiskNumber:         4,
		DevicePath:         `\\.\PHYSICALDRIVE4`,
		Model:              "NoSerial USB Flash",
		WMISerial:          "   ",
		IOCTLSerial:        "",
		UniqueID:           "",
		WMICapacityBytes:   32010928128,
		IOCTLCapacityBytes: 32010928128,
		Bus:                BusSATA,
		WMIMediaType:       3,
	}

	got := BuildDriveInfo(probe)

	if got.Eligibility != Blocked {
		t.Fatalf("Eligibility = %q, want %q", got.Eligibility, Blocked)
	}
	if got.Identity.DisplaySerial() != "" {
		t.Fatalf("DisplaySerial() = %q, want empty", got.Identity.DisplaySerial())
	}
	joined := strings.ToLower(strings.Join(got.BlockReasons, "; "))
	if !strings.Contains(joined, "serial") || !strings.Contains(joined, "unique id") {
		t.Fatalf("BlockReasons %v should explain missing serial/unique ID", got.BlockReasons)
	}

	// Non-empty UniqueID with blank serial should satisfy identity requirement.
	probe.UniqueID = "eui.002538B511B01234"
	gotWithUID := BuildDriveInfo(probe)
	if gotWithUID.Eligibility != EligibleOverwrite {
		t.Fatalf("Eligibility with UniqueID = %q, want %q (reasons: %v)", gotWithUID.Eligibility, EligibleOverwrite, gotWithUID.BlockReasons)
	}
	if gotWithUID.Identity.DisplaySerial() != "eui.002538B511B01234" {
		t.Fatalf("DisplaySerial() = %q, want UniqueID fallback", gotWithUID.Identity.DisplaySerial())
	}
}

func TestBuildDriveInfo_NVMeSanicapPrecedence(t *testing.T) {
	cases := []struct {
		name          string
		sanicap       *uint32
		wantSupported bool
		wantMethod    SanitizeMethod
		wantElig      Eligibility
	}{
		{
			name:          "bit0_and_bit1_prefers_block_erase",
			sanicap:       uint32Ptr(0x03),
			wantSupported: true,
			wantMethod:    SanitizeBlockErase,
			wantElig:      EligibleNativeSanitize,
		},
		{
			name:          "all_bits_prefers_block_erase",
			sanicap:       uint32Ptr(0x07),
			wantSupported: true,
			wantMethod:    SanitizeBlockErase,
			wantElig:      EligibleNativeSanitize,
		},
		{
			name:          "bit0_only_uses_crypto_erase",
			sanicap:       uint32Ptr(0x01),
			wantSupported: true,
			wantMethod:    SanitizeCryptoErase,
			wantElig:      EligibleNativeSanitize,
		},
		{
			name:          "bit2_only_uses_default",
			sanicap:       uint32Ptr(0x04),
			wantSupported: true,
			wantMethod:    SanitizeDefault,
			wantElig:      EligibleNativeSanitize,
		},
		{
			name:          "zero_sanicap_blocked",
			sanicap:       uint32Ptr(0x00),
			wantSupported: false,
			wantMethod:    SanitizeNone,
			wantElig:      Blocked,
		},
		{
			name:          "nil_sanicap_blocked",
			sanicap:       nil,
			wantSupported: false,
			wantMethod:    SanitizeNone,
			wantElig:      Blocked,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probe := RawDiskProbe{
				DiskNumber:         5,
				DevicePath:         `\\.\PHYSICALDRIVE5`,
				Model:              "Samsung SSD 980 PRO 1TB",
				WMISerial:          "0025_38B5_11B0_1234.",
				IOCTLSerial:        "0025_38B5_11B0_1234.",
				WMICapacityBytes:   1000204886016,
				IOCTLCapacityBytes: 1000204886016,
				LogicalSectorBytes: 512,
				Bus:                BusNVMe,
				WMIMediaType:       4,
				NVMeSanicap:        tc.sanicap,
			}

			got := BuildDriveInfo(probe)
			if got.Identity.Media != MediaNVMe {
				t.Fatalf("Media = %q, want %q", got.Identity.Media, MediaNVMe)
			}
			if got.NativeSanitizeSupported != tc.wantSupported {
				t.Fatalf("NativeSanitizeSupported = %v, want %v", got.NativeSanitizeSupported, tc.wantSupported)
			}
			if got.NativeSanitizeMethod != tc.wantMethod {
				t.Fatalf("NativeSanitizeMethod = %q, want %q", got.NativeSanitizeMethod, tc.wantMethod)
			}
			if got.Eligibility != tc.wantElig {
				t.Fatalf("Eligibility = %q, want %q (reasons: %v)", got.Eligibility, tc.wantElig, got.BlockReasons)
			}
		})
	}
}

func TestBuildDriveInfo_SATASSDWord59Bit12(t *testing.T) {
	base := RawDiskProbe{
		DiskNumber:         6,
		DevicePath:         `\\.\PHYSICALDRIVE6`,
		Model:              "Crucial MX500 500GB",
		WMISerial:          "2104E4F80001",
		IOCTLSerial:        "2104E4F80001",
		WMICapacityBytes:   500107862016,
		IOCTLCapacityBytes: 500107862016,
		LogicalSectorBytes: 512,
		Bus:                BusSATA,
		WMIMediaType:       4,
	}

	supportedProbe := base
	supportedProbe.ATAWord59 = uint16Ptr(0x1000)
	gotSupported := BuildDriveInfo(supportedProbe)
	if gotSupported.Identity.Media != MediaSSD {
		t.Fatalf("Media = %q, want %q", gotSupported.Identity.Media, MediaSSD)
	}
	if !gotSupported.NativeSanitizeSupported {
		t.Fatalf("NativeSanitizeSupported = false, want true")
	}
	if gotSupported.NativeSanitizeMethod != SanitizeSATADefault {
		t.Fatalf("NativeSanitizeMethod = %q, want %q", gotSupported.NativeSanitizeMethod, SanitizeSATADefault)
	}
	if gotSupported.Eligibility != EligibleNativeSanitize {
		t.Fatalf("Eligibility = %q, want %q", gotSupported.Eligibility, EligibleNativeSanitize)
	}
	if !strings.Contains(gotSupported.NativeSanitizeNote, "IOCTL_STORAGE_REINITIALIZE_MEDIA") {
		t.Fatalf("NativeSanitizeNote = %q, expected runtime driver rejection disclosure", gotSupported.NativeSanitizeNote)
	}

	unsupportedProbe := base
	unsupportedProbe.ATAWord59 = uint16Ptr(0x0000)
	gotUnsupported := BuildDriveInfo(unsupportedProbe)
	if gotUnsupported.NativeSanitizeSupported {
		t.Fatalf("NativeSanitizeSupported = true for Word59=0x0000, want false")
	}
	if gotUnsupported.Eligibility != Blocked {
		t.Fatalf("Eligibility = %q, want %q", gotUnsupported.Eligibility, Blocked)
	}
}

func TestBuildDriveInfo_CapacityConflictBlocked(t *testing.T) {
	base := RawDiskProbe{
		DiskNumber:         7,
		DevicePath:         `\\.\PHYSICALDRIVE7`,
		Model:              "TOSHIBA HDWD110",
		WMISerial:          "79K123456",
		IOCTLSerial:        "79K123456",
		UniqueID:           "5000039FF1234567",
		WMICapacityBytes:   1000204886016,
		IOCTLCapacityBytes: 1000204886016,
		LogicalSectorBytes: 512,
		Bus:                BusSATA,
		WMIMediaType:       3,
	}

	t.Run("wmi_vs_ioctl_capacity_mismatch", func(t *testing.T) {
		p := base
		p.IOCTLCapacityBytes = p.WMICapacityBytes - 512
		got := BuildDriveInfo(p)
		if got.Eligibility != Blocked {
			t.Fatalf("Eligibility = %q, want %q", got.Eligibility, Blocked)
		}
		if len(got.BlockReasons) == 0 || !strings.Contains(strings.ToLower(strings.Join(got.BlockReasons, " ")), "capacity") {
			t.Fatalf("expected capacity conflict block reason, got %v", got.BlockReasons)
		}
	})

	t.Run("zero_ioctl_capacity_blocked", func(t *testing.T) {
		p := base
		p.IOCTLCapacityBytes = 0
		got := BuildDriveInfo(p)
		if got.Eligibility != Blocked {
			t.Fatalf("Eligibility = %q, want %q", got.Eligibility, Blocked)
		}
	})

	t.Run("serial_mismatch_between_wmi_and_ioctl", func(t *testing.T) {
		p := base
		p.IOCTLSerial = "99Z999999"
		got := BuildDriveInfo(p)
		if got.Eligibility != Blocked {
			t.Fatalf("Eligibility = %q, want %q", got.Eligibility, Blocked)
		}
		if !strings.Contains(strings.ToLower(strings.Join(got.BlockReasons, " ")), "serial") {
			t.Fatalf("expected serial conflict block reason, got %v", got.BlockReasons)
		}
	})

	t.Run("readonly_drive_blocked", func(t *testing.T) {
		p := base
		p.IsReadOnly = true
		got := BuildDriveInfo(p)
		if got.Eligibility != Blocked {
			t.Fatalf("Eligibility = %q, want %q", got.Eligibility, Blocked)
		}
	})

	t.Run("offline_drive_blocked", func(t *testing.T) {
		p := base
		p.IsOffline = true
		got := BuildDriveInfo(p)
		if got.Eligibility != Blocked {
			t.Fatalf("Eligibility = %q, want %q", got.Eligibility, Blocked)
		}
	})

	t.Run("scm_media_blocked", func(t *testing.T) {
		p := base
		p.WMIMediaType = 5
		got := BuildDriveInfo(p)
		if got.Identity.Media != MediaSCM {
			t.Fatalf("Media = %q, want %q", got.Identity.Media, MediaSCM)
		}
		if got.Eligibility != Blocked {
			t.Fatalf("Eligibility = %q, want %q", got.Eligibility, Blocked)
		}
	})

	t.Run("stable_identity_matches", func(t *testing.T) {
		id := StableIdentity{
			Serial:        "SN-1234",
			UniqueID:      "naa.5000039FF1234567",
			Model:         "TOSHIBA HDWD110",
			CapacityBytes: 1000204886016,
			Bus:           BusSATA,
			Media:         MediaHDD,
		}
		sameTrimmed := StableIdentity{
			Serial:        "  sn-1234  ",
			UniqueID:      " NAA.5000039FF1234567 ",
			Model:         " TOSHIBA HDWD110 ",
			CapacityBytes: 1000204886016,
			Bus:           BusSATA,
			Media:         MediaHDD,
		}
		if !id.Matches(sameTrimmed) {
			t.Fatalf("expected trimmed/case-normalized identity to match")
		}

		diffCap := id
		diffCap.CapacityBytes++
		if id.Matches(diffCap) {
			t.Fatalf("expected capacity mismatch to fail Matches")
		}

		diffSerial := id
		diffSerial.Serial = "SN-9999"
		if id.Matches(diffSerial) {
			t.Fatalf("expected serial mismatch to fail Matches")
		}

		diffUID := id
		diffUID.UniqueID = "naa.OTHER"
		if id.Matches(diffUID) {
			t.Fatalf("expected UniqueID mismatch to fail Matches")
		}

		diffBus := id
		diffBus.Bus = BusUSB
		if id.Matches(diffBus) {
			t.Fatalf("expected Bus mismatch to fail Matches")
		}

		diffMedia := id
		diffMedia.Media = MediaSSD
		if id.Matches(diffMedia) {
			t.Fatalf("expected Media mismatch to fail Matches")
		}

		emptyA := StableIdentity{Model: "M", CapacityBytes: 100, Bus: BusSATA, Media: MediaHDD}
		emptyB := StableIdentity{Model: "M", CapacityBytes: 100, Bus: BusSATA, Media: MediaHDD}
		if emptyA.Matches(emptyB) {
			t.Fatalf("empty serial and UniqueID must never match")
		}
	})

	t.Run("parse_usb_vid_pid", func(t *testing.T) {
		if got := ParseUSBVidPid(`USB\VID_152D&PID_0583\12345`); got != "152D:0583" {
			t.Fatalf("ParseUSBVidPid = %q, want 152D:0583", got)
		}
		if got := ParseUSBVidPid(`usb\vid_0bda&pid_9210&mi_00\abc`); got != "0BDA:9210" {
			t.Fatalf("ParseUSBVidPid lowercase = %q, want 0BDA:9210", got)
		}
		if got := ParseUSBVidPid(`USBSTOR\DISK&VEN_GENERIC&PROD_FLASH\0001`); got != "" {
			t.Fatalf("ParseUSBVidPid without VID/PID = %q, want empty", got)
		}
	})
}

func TestStringsFromVariantValues(t *testing.T) {
	if got := stringsFromVariantValues(nil); got != nil {
		t.Fatalf("stringsFromVariantValues(nil) = %v, want nil", got)
	}
	values := []any{
		`C:\`,
		42,
		nil,
		`\\?\Volume{11111111-1111-1111-1111-111111111111}\`,
	}
	got := stringsFromVariantValues(values)
	if len(got) != 2 || got[0] != `C:\` || got[1] != `\\?\Volume{11111111-1111-1111-1111-111111111111}\` {
		t.Fatalf("stringsFromVariantValues = %v, want 2 path strings", got)
	}
}

func TestBuildDriveInfo_BusRAIDBlockedFailClosed(t *testing.T) {
	probe := RawDiskProbe{
		DiskNumber:         8,
		DevicePath:         `\\.\PHYSICALDRIVE8`,
		Model:              "AMD-RAID Array",
		WMISerial:          "RAID-0001",
		IOCTLSerial:        "RAID-0001",
		WMICapacityBytes:   2000398934016,
		IOCTLCapacityBytes: 2000398934016,
		LogicalSectorBytes: 512,
		Bus:                BusRAID,
		WMIMediaType:       3,
	}

	got := BuildDriveInfo(probe)
	if got.Eligibility != Blocked {
		t.Fatalf("BusRAID Eligibility = %q, want %q", got.Eligibility, Blocked)
	}
	if !strings.HasPrefix(got.StatusLabel, "Blocked") {
		t.Fatalf("BusRAID StatusLabel = %q, want Blocked prefix", got.StatusLabel)
	}
	joined := strings.Join(got.BlockReasons, "; ")
	if !strings.Contains(joined, "RAID array whose underlying physical members cannot be safely resolved") {
		t.Fatalf("BusRAID BlockReasons = %v, expected explicit RAID reason", got.BlockReasons)
	}
}

func TestParseStorageDeviceIDDescriptor_FiltersNonDeviceAssociations(t *testing.T) {
	makeRec := func(codeSet uint32, idType uint32, assoc uint32, payload []byte) []byte {
		recLen := 16 + len(payload)
		if rem := recLen % 4; rem != 0 {
			recLen += 4 - rem
		}
		buf := make([]byte, recLen)
		binary.LittleEndian.PutUint32(buf[0:4], codeSet)
		binary.LittleEndian.PutUint32(buf[4:8], idType)
		binary.LittleEndian.PutUint16(buf[8:10], uint16(len(payload)))
		binary.LittleEndian.PutUint16(buf[10:12], uint16(recLen))
		binary.LittleEndian.PutUint32(buf[12:16], assoc)
		copy(buf[16:], payload)
		return buf
	}

	recs := [][]byte{
		makeRec(1, 3, 1, []byte{0xAA, 0xBB, 0xCC, 0xDD, 0x01, 0x02, 0x03, 0x04}), // Port -> skip
		makeRec(2, 8, 2, []byte("target-port-id")),                               // Target -> skip
		makeRec(1, 3, 0, []byte{0x50, 0x01, 0x4E, 0xE2, 0x65, 0x43, 0x21, 0x00}), // Device NAA -> keep
		makeRec(3, 8, 0, []byte("eui.002538B511B01234\x00")),                     // Device UTF-8 -> keep
		makeRec(1, 2, 0, make([]byte, 8)),                                        // All zero -> skip
	}
	var body []byte
	for _, r := range recs {
		body = append(body, r...)
	}
	desc := make([]byte, 12+len(body))
	binary.LittleEndian.PutUint32(desc[0:4], 1)
	binary.LittleEndian.PutUint32(desc[4:8], uint32(len(desc)))
	binary.LittleEndian.PutUint32(desc[8:12], uint32(len(recs)))
	copy(desc[12:], body)

	ids := ParseStorageDeviceIDDescriptor(desc)
	if len(ids) != 3 {
		t.Fatalf("ParseStorageDeviceIDDescriptor = %v (len=%d), want 3 IDs (hex NAA + UTF8 EUI + EUI hex)", ids, len(ids))
	}
	if ids[0] != "50014EE265432100" {
		t.Fatalf("ids[0] = %q, want 50014EE265432100", ids[0])
	}
	if ids[1] != "eui.002538B511B01234" {
		t.Fatalf("ids[1] = %q, want eui.002538B511B01234", ids[1])
	}
	if !MatchesAnyUniqueID("naa.50014ee2-6543-2100", ids) {
		t.Fatalf("MatchesAnyUniqueID should match normalized NAA token")
	}
}

func TestParsePartitionAccessPathsAndVolumeSummary_DirectoryMountPoints(t *testing.T) {
	volumesByPath := map[string]wmiVolumeRecord{
		`\\?\VOLUME{22222222-2222-2222-2222-222222222222}`: {
			GUID:       `\\?\Volume{22222222-2222-2222-2222-222222222222}\`,
			MountPoint: "",
			Label:      "MountedData",
			FileSystem: "NTFS",
			SizeBytes:  1024 * 1024 * 1024,
		},
	}
	volumesByLetter := map[string]wmiVolumeRecord{
		`C:\`: {
			GUID:       `\\?\Volume{11111111-1111-1111-1111-111111111111}\`,
			MountPoint: `C:\`,
			Label:      "SystemOS",
			FileSystem: "NTFS",
			SizeBytes:  500 * 1024 * 1024 * 1024,
		},
		`D:\`: {
			GUID:       `\\?\Volume{33333333-3333-3333-3333-333333333333}\`,
			MountPoint: `D:\`,
			Label:      "ScratchHDD",
			FileSystem: "NTFS",
			SizeBytes:  2000 * 1024 * 1024 * 1024,
		},
	}

	letterDir, mountDir, guidDir := parsePartitionAccessPaths("", []string{
		`C:\mnt\data\`,
		`\\?\Volume{22222222-2222-2222-2222-222222222222}\`,
	})
	if letterDir != "" || mountDir != `C:\mnt\data\` || guidDir != `\\?\Volume{22222222-2222-2222-2222-222222222222}\` {
		t.Fatalf("parsePartitionAccessPaths(C:\\mnt\\data\\) = (%q, %q, %q)", letterDir, mountDir, guidDir)
	}

	dirVol := buildPartitionVolumeSummary(
		1, "", []string{`C:\mnt\data\`, `\\?\Volume{22222222-2222-2222-2222-222222222222}\`},
		"", 0, false, false, false, 1024, volumesByPath, volumesByLetter,
	)
	if dirVol.MountPoint != `C:\mnt\data\` {
		t.Fatalf("directory mount point truncated or overwritten: got %q, want C:\\mnt\\data\\", dirVol.MountPoint)
	}
	if dirVol.Label != "MountedData" {
		t.Fatalf("directory mount matched wrong volume (e.g. C:\\): Label=%q, want MountedData", dirVol.Label)
	}

	// Ensure unmapped directory mount point never falls back to volumesByLetter["C:\\"].
	unmappedDirVol := buildPartitionVolumeSummary(
		1, "", []string{`C:\mnt\data\`},
		"", 0, false, false, false, 2048, volumesByPath, volumesByLetter,
	)
	if unmappedDirVol.MountPoint != `C:\mnt\data\` || unmappedDirVol.Label != "" {
		t.Fatalf("unmapped C:\\mnt\\data\\ must not match C:\\ volume: got %+v", unmappedDirVol)
	}

	// Root drive letter D:\ still extracts root letter and resolves volumesByLetter["D:\\"].
	letterRoot, mountRoot, _ := parsePartitionAccessPaths("", []string{`d:\`})
	if letterRoot != `D:\` || mountRoot != `D:\` {
		t.Fatalf("parsePartitionAccessPaths(d:\\) = (%q, %q), want (D:\\, D:\\)", letterRoot, mountRoot)
	}
	rootVol := buildPartitionVolumeSummary(
		1, "", []string{`d:\`},
		"", 0, false, false, false, 4096, volumesByPath, volumesByLetter,
	)
	if rootVol.MountPoint != `D:\` || rootVol.Label != "ScratchHDD" {
		t.Fatalf("root D:\\ volume summary = %+v, want MountPoint=D:\\ Label=ScratchHDD", rootVol)
	}
}

func TestClassifyCOMInitCode_32BitHRESULTComparison(t *testing.T) {
	signExtendedRPC := uintptr(0xFFFFFFFF80010106)
	uninit, ok := classifyCOMInitCode(signExtendedRPC)
	if !ok || uninit {
		t.Fatalf("classifyCOMInitCode(0xFFFFFFFF80010106) = (%v, %v), want (false, true)", uninit, ok)
	}
	uninitSFalse, okSFalse := classifyCOMInitCode(uintptr(0x00000001))
	if !okSFalse || !uninitSFalse {
		t.Fatalf("classifyCOMInitCode(S_FALSE) = (%v, %v), want (true, true)", uninitSFalse, okSFalse)
	}
	if _, okFail := classifyCOMInitCode(uintptr(0xFFFFFFFF80004005)); okFail {
		t.Fatalf("classifyCOMInitCode(E_FAIL) should return ok=false")
	}
}

func TestBuildDriveInfo_RemovableUSBFlashThumbDrive(t *testing.T) {
	// Reproduces exact live Windows 11 Disk 1 8 GB USB thumb drive hardware probe.
	probe := RawDiskProbe{
		DiskNumber:          1,
		DevicePath:          `\\.\PHYSICALDRIVE1`,
		Model:               "Generic Physical Disk",
		WMISerial:           "047902743090",
		IOCTLSerial:         "047902743090",
		UniqueID:            `USBSTOR\DISK&VEN_&PROD_&REV_PMAP\0707395F1B7F4924&0:YellowBox`,
		WMICapacityBytes:    8011120640,
		IOCTLCapacityBytes:  8011120640,
		LogicalSectorBytes:  512,
		PhysicalSectorBytes: 512,
		Bus:                 BusUSB,
		WMIMediaType:        0, // Unspecified
		SpindleSpeed:        0,
		RemovableMedia:      true,
		PnPDeviceID:         `USBSTOR\DISK&VEN_&PROD_&REV_PMAP\0707395F1B7F4924&0`,
	}

	got := BuildDriveInfo(probe)

	if got.Identity.Media != MediaRemovableFlash {
		t.Fatalf("Identity.Media = %q, want %q", got.Identity.Media, MediaRemovableFlash)
	}
	if got.Identity.Bus != BusUSB {
		t.Fatalf("Identity.Bus = %q, want %q", got.Identity.Bus, BusUSB)
	}
	if got.Eligibility != EligibleOverwrite {
		t.Fatalf("Eligibility = %q, want %q (block reasons: %v)", got.Eligibility, EligibleOverwrite, got.BlockReasons)
	}
	if got.StatusLabel != "Eligible · overwrite (USB flash)" {
		t.Fatalf("StatusLabel = %q, want %q", got.StatusLabel, "Eligible · overwrite (USB flash)")
	}
	if !got.IsUSB || !got.IsRemovable {
		t.Fatalf("expected IsUSB=true and IsRemovable=true, got IsUSB=%v IsRemovable=%v", got.IsUSB, got.IsRemovable)
	}
	if got.NativeSanitizeSupported || got.NativeSanitizeMethod != SanitizeNone {
		t.Fatalf("expected NativeSanitizeSupported=false and SanitizeNone, got %v / %q", got.NativeSanitizeSupported, got.NativeSanitizeMethod)
	}
	const wantNote = "Removable USB flash drives do not expose ATA/NVMe firmware sanitize. Host overwrite is available, though wear-leveled/spare flash blocks outside host-visible LBAs cannot be independently verified."
	if got.NativeSanitizeNote != wantNote {
		t.Fatalf("NativeSanitizeNote = %q, want %q", got.NativeSanitizeNote, wantNote)
	}
	if len(got.BlockReasons) != 0 {
		t.Fatalf("BlockReasons = %v, want empty", got.BlockReasons)
	}

	// Removable USB thumb drive with NO serial AND NO unique ID MUST still stay Blocked.
	noID := probe
	noID.WMISerial = ""
	noID.IOCTLSerial = ""
	noID.UniqueID = ""
	gotNoID := BuildDriveInfo(noID)
	if gotNoID.Identity.Media != MediaRemovableFlash {
		t.Fatalf("noID Identity.Media = %q, want %q", gotNoID.Identity.Media, MediaRemovableFlash)
	}
	if gotNoID.Eligibility != Blocked {
		t.Fatalf("removable USB thumb drive without serial/unique ID got Eligibility=%q, want %q", gotNoID.Eligibility, Blocked)
	}
	joined := strings.ToLower(strings.Join(gotNoID.BlockReasons, "; "))
	if !strings.Contains(joined, "serial") || !strings.Contains(joined, "unique id") {
		t.Fatalf("BlockReasons %v should explain missing serial/unique ID", gotNoID.BlockReasons)
	}
}

func TestMergeWMIAndIOCTL_PropagatesRemovableMedia(t *testing.T) {
	wmiOnly := mergeWMIAndIOCTL(
		&wmiDiskRecord{DiskNumber: 1, Bus: BusUSB, RemovableMedia: true},
		`\\.\PHYSICALDRIVE1`,
		RawDiskProbe{},
		false,
	)
	if !wmiOnly.RemovableMedia {
		t.Fatalf("expected RemovableMedia=true from WMI record")
	}

	ioctlOnly := mergeWMIAndIOCTL(
		&wmiDiskRecord{DiskNumber: 1, Bus: BusUSB, RemovableMedia: false},
		`\\.\PHYSICALDRIVE1`,
		RawDiskProbe{RemovableMedia: true, Bus: BusUSB},
		true,
	)
	if !ioctlOnly.RemovableMedia {
		t.Fatalf("expected RemovableMedia=true propagated from IOCTL probe")
	}

	fixedBridge := mergeWMIAndIOCTL(
		&wmiDiskRecord{DiskNumber: 1, Bus: BusUSB, RemovableMedia: false},
		`\\.\PHYSICALDRIVE1`,
		RawDiskProbe{RemovableMedia: false, Bus: BusUSB},
		true,
	)
	if fixedBridge.RemovableMedia {
		t.Fatalf("expected RemovableMedia=false for fixed USB bridge")
	}
}

package systemguard

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"

	"cleanslate/internal/discovery"

	"golang.org/x/sys/windows"
)

func makeEligibleHDD(diskNum uint32, model string, serial string) discovery.DriveInfo {
	return discovery.DriveInfo{
		DiskNumber: diskNum,
		DevicePath: fmt.Sprintf(`\\.\PHYSICALDRIVE%d`, diskNum),
		Identity: discovery.StableIdentity{
			Serial:        serial,
			Model:         model,
			CapacityBytes: 1000204886016,
			Bus:           discovery.BusSATA,
			Media:         discovery.MediaHDD,
		},
		LogicalSectorBytes:  512,
		PhysicalSectorBytes: 4096,
		Eligibility:         discovery.EligibleOverwrite,
		StatusLabel:         "Eligible · overwrite",
	}
}

func makeEligibleNVMe(diskNum uint32, model string, serial string) discovery.DriveInfo {
	return discovery.DriveInfo{
		DiskNumber: diskNum,
		DevicePath: fmt.Sprintf(`\\.\PHYSICALDRIVE%d`, diskNum),
		Identity: discovery.StableIdentity{
			Serial:        serial,
			Model:         model,
			CapacityBytes: 1000204886016,
			Bus:           discovery.BusNVMe,
			Media:         discovery.MediaNVMe,
		},
		LogicalSectorBytes:      512,
		PhysicalSectorBytes:     512,
		NativeSanitizeSupported: true,
		NativeSanitizeMethod:    discovery.SanitizeBlockErase,
		Eligibility:             discovery.EligibleNativeSanitize,
		StatusLabel:             "Eligible · native sanitize",
	}
}

func TestEvaluate_ProtectsActiveOSBootWinREAndPagefile(t *testing.T) {
	drives := []discovery.DriveInfo{
		makeEligibleNVMe(0, "Samsung SSD 990 PRO 1TB", "NVME-0000"),
		makeEligibleHDD(1, "WDC WD10EZEX", "HDD-1111"),
		makeEligibleHDD(2, "Seagate Barracuda 2TB", "HDD-2222"),
		makeEligibleHDD(3, "Toshiba P300", "HDD-3333"),
	}

	topo := TopologySnapshot{
		VolumeExtents: []VolumeExtent{
			{VolumeGUID: `\\?\Volume{00000000-0000-0000-0000-000000000001}\`, MountPoint: `C:\`, DiskNumbers: []uint32{0}},
			{VolumeGUID: `\\?\Volume{00000000-0000-0000-0000-000000000002}\`, MountPoint: `D:\`, DiskNumbers: []uint32{1}},
			{VolumeGUID: `\\?\Volume{00000000-0000-0000-0000-000000000003}\`, MountPoint: `E:\`, DiskNumbers: []uint32{2}},
		},
		TotalMappedVolumes: 3,
		ActiveOSDisks:      map[uint32]string{0: `C:\`},
		ActiveBootDisks:    map[uint32]string{0: `EFI System Partition`},
		ActiveWinREDisks:   map[uint32]string{0: `\Recovery\WindowsRE`},
		PagefileDisks:      map[uint32]string{1: `D:\pagefile.sys`},
		HiberOrDumpDisks:   map[uint32]string{3: `hiberfil.sys`},
	}

	got := Evaluate(drives, topo)

	if got.GlobalBlockReason != "" {
		t.Fatalf("GlobalBlockReason = %q, want empty", got.GlobalBlockReason)
	}
	if got.MappedVolumeCount != 3 {
		t.Fatalf("MappedVolumeCount = %d, want 3", got.MappedVolumeCount)
	}
	if len(got.Drives) != 4 {
		t.Fatalf("len(Drives) = %d, want 4", len(got.Drives))
	}

	// Disk 0: Active OS + Boot + WinRE -> Protected
	d0 := got.Drives[0]
	if d0.Eligibility != discovery.Protected {
		t.Fatalf("Disk 0 Eligibility = %q, want %q", d0.Eligibility, discovery.Protected)
	}
	if !strings.HasPrefix(d0.StatusLabel, "Protected") {
		t.Fatalf("Disk 0 StatusLabel = %q, want prefix Protected", d0.StatusLabel)
	}
	d0Reasons := strings.ToLower(strings.Join(d0.BlockReasons, " | "))
	for _, want := range []string{"os", "boot", "winre"} {
		if !strings.Contains(d0Reasons, want) {
			t.Fatalf("Disk 0 BlockReasons %v missing %q", d0.BlockReasons, want)
		}
	}

	// Disk 1: Active Pagefile -> Protected
	d1 := got.Drives[1]
	if d1.Eligibility != discovery.Protected {
		t.Fatalf("Disk 1 Eligibility = %q, want %q", d1.Eligibility, discovery.Protected)
	}
	if !strings.HasPrefix(d1.StatusLabel, "Protected") {
		t.Fatalf("Disk 1 StatusLabel = %q, want prefix Protected", d1.StatusLabel)
	}
	if !strings.Contains(strings.ToLower(strings.Join(d1.BlockReasons, " ")), "pagefile") {
		t.Fatalf("Disk 1 BlockReasons %v should mention pagefile", d1.BlockReasons)
	}

	// Disk 2: Clean -> stays EligibleOverwrite
	d2 := got.Drives[2]
	if d2.Eligibility != discovery.EligibleOverwrite {
		t.Fatalf("Disk 2 Eligibility = %q, want %q (reasons: %v)", d2.Eligibility, discovery.EligibleOverwrite, d2.BlockReasons)
	}
	if len(d2.BlockReasons) != 0 {
		t.Fatalf("Disk 2 BlockReasons = %v, want empty", d2.BlockReasons)
	}
	if d2.StatusLabel != "Eligible · overwrite" {
		t.Fatalf("Disk 2 StatusLabel = %q, want %q", d2.StatusLabel, "Eligible · overwrite")
	}

	// Disk 3: HiberOrDump -> Protected
	d3 := got.Drives[3]
	if d3.Eligibility != discovery.Protected {
		t.Fatalf("Disk 3 Eligibility = %q, want %q", d3.Eligibility, discovery.Protected)
	}
	if !strings.HasPrefix(d3.StatusLabel, "Protected") {
		t.Fatalf("Disk 3 StatusLabel = %q, want prefix Protected", d3.StatusLabel)
	}
}

func TestEvaluate_AllowsRetiredForeignWindowsDriveWithWarningMetadata(t *testing.T) {
	d2 := makeEligibleHDD(2, "Retired OS SATA HDD", "OLD-WIN-2222")
	d2.Volumes = []discovery.VolumeSummary{
		{GUID: `\\?\Volume{aaaa}\`, Role: "EFI System Partition", SizeBytes: 100 * 1024 * 1024},
		{GUID: `\\?\Volume{bbbb}\`, MountPoint: `F:\`, Label: "OldWindows", FileSystem: "NTFS", Role: "Partition 2"},
		{GUID: `\\?\Volume{cccc}\`, Role: "Recovery", SizeBytes: 600 * 1024 * 1024},
	}

	drives := []discovery.DriveInfo{
		makeEligibleNVMe(0, "Host OS NVMe", "HOST-0000"),
		d2,
	}

	topo := TopologySnapshot{
		VolumeExtents: []VolumeExtent{
			{VolumeGUID: `\\?\Volume{1111}\`, MountPoint: `C:\`, DiskNumbers: []uint32{0}},
			{VolumeGUID: `\\?\Volume{bbbb}\`, MountPoint: `F:\`, DiskNumbers: []uint32{2}},
		},
		ActiveOSDisks:   map[uint32]string{0: `C:\`},
		ActiveBootDisks: map[uint32]string{0: `EFI System Partition`},
		ForeignOSDisks: map[uint32][]string{
			0: {"EFI System Partition"}, // Must NOT annotate protected active OS disk
			2: {"EFI System Partition", "Recovery"},
		},
	}

	got := Evaluate(drives, topo)

	if got.GlobalBlockReason != "" {
		t.Fatalf("GlobalBlockReason = %q, want empty", got.GlobalBlockReason)
	}

	gotHost := got.Drives[0]
	if gotHost.Eligibility != discovery.Protected {
		t.Fatalf("Disk 0 Eligibility = %q, want %q", gotHost.Eligibility, discovery.Protected)
	}
	if len(gotHost.ForeignOSPartitions) != 0 {
		t.Fatalf("Protected Disk 0 ForeignOSPartitions = %v, want empty", gotHost.ForeignOSPartitions)
	}

	gotForeign := got.Drives[1]
	if gotForeign.Eligibility != discovery.EligibleOverwrite {
		t.Fatalf("Foreign Disk 2 Eligibility = %q, want %q (reasons: %v)", gotForeign.Eligibility, discovery.EligibleOverwrite, gotForeign.BlockReasons)
	}
	if len(gotForeign.BlockReasons) != 0 {
		t.Fatalf("Foreign Disk 2 BlockReasons = %v, want empty", gotForeign.BlockReasons)
	}
	if len(gotForeign.ForeignOSPartitions) != 2 ||
		gotForeign.ForeignOSPartitions[0] != "EFI System Partition" ||
		gotForeign.ForeignOSPartitions[1] != "Recovery" {
		t.Fatalf("ForeignOSPartitions = %v, want [EFI System Partition, Recovery]", gotForeign.ForeignOSPartitions)
	}
	if !gotForeign.Volumes[0].IsForeignOS || gotForeign.Volumes[1].IsForeignOS || !gotForeign.Volumes[2].IsForeignOS {
		t.Fatalf("Volumes IsForeignOS flags = [%v %v %v], want [true false true]",
			gotForeign.Volumes[0].IsForeignOS, gotForeign.Volumes[1].IsForeignOS, gotForeign.Volumes[2].IsForeignOS)
	}
}

func TestEvaluate_SpannedMultiDiskVolumeProtectsAllMembers(t *testing.T) {
	drives := []discovery.DriveInfo{
		makeEligibleNVMe(0, "Host OS NVMe", "HOST-0000"),
		makeEligibleHDD(1, "Spanned Disk A", "SPAN-1111"),
		makeEligibleHDD(2, "Spanned Disk B", "SPAN-2222"),
		makeEligibleNVMe(3, "Clean NVMe Target", "CLEAN-3333"),
	}

	topo := TopologySnapshot{
		VolumeExtents: []VolumeExtent{
			{VolumeGUID: `\\?\Volume{0001}\`, MountPoint: `C:\`, DiskNumbers: []uint32{0}},
			{VolumeGUID: `\\?\Volume{0002}\`, MountPoint: `E:\`, DiskNumbers: []uint32{1, 2}},
		},
		ActiveOSDisks: map[uint32]string{0: `C:\`},
	}

	got := Evaluate(drives, topo)

	if got.GlobalBlockReason != "" {
		t.Fatalf("GlobalBlockReason = %q, want empty", got.GlobalBlockReason)
	}
	if got.MappedVolumeCount != 2 {
		t.Fatalf("MappedVolumeCount = %d, want 2", got.MappedVolumeCount)
	}

	for _, idx := range []int{1, 2} {
		d := got.Drives[idx]
		if d.Eligibility != discovery.Protected {
			t.Fatalf("Disk %d Eligibility = %q, want %q", d.DiskNumber, d.Eligibility, discovery.Protected)
		}
		if !strings.HasPrefix(d.StatusLabel, "Protected") {
			t.Fatalf("Disk %d StatusLabel = %q, want Protected prefix", d.DiskNumber, d.StatusLabel)
		}
		joined := strings.ToLower(strings.Join(d.BlockReasons, " "))
		if !strings.Contains(joined, "spanned") && !strings.Contains(joined, "multi-disk") {
			t.Fatalf("Disk %d BlockReasons %v should explain spanned/multi-disk volume", d.DiskNumber, d.BlockReasons)
		}
	}

	if got.Drives[3].Eligibility != discovery.EligibleNativeSanitize {
		t.Fatalf("Disk 3 Eligibility = %q, want %q", got.Drives[3].Eligibility, discovery.EligibleNativeSanitize)
	}
}

func TestEvaluate_UnresolvedVolumeFailsClosedAcrossAllDrives(t *testing.T) {
	baseDrives := []discovery.DriveInfo{
		makeEligibleNVMe(0, "Host OS NVMe", "HOST-0000"),
		makeEligibleHDD(1, "Clean HDD", "CLEAN-1111"),
		makeEligibleNVMe(2, "Clean NVMe", "CLEAN-2222"),
	}

	t.Run("non_benign_volume_extent_error_blocks_all_drives", func(t *testing.T) {
		topo := TopologySnapshot{
			VolumeExtents: []VolumeExtent{
				{VolumeGUID: `\\?\Volume{0001}\`, MountPoint: `C:\`, DiskNumbers: []uint32{0}},
				{VolumeGUID: `\\?\Volume{9999}\`, MountPoint: `Z:\`, BenignNonDisk: false, Err: errors.New("access denied")},
			},
			ActiveOSDisks: map[uint32]string{0: `C:\`},
		}

		got := Evaluate(baseDrives, topo)

		if got.GlobalBlockReason == "" {
			t.Fatalf("GlobalBlockReason is empty, want fail-closed global block reason")
		}
		for i, d := range got.Drives {
			if d.Eligibility != discovery.Blocked {
				t.Fatalf("Drives[%d] Eligibility = %q, want %q", i, d.Eligibility, discovery.Blocked)
			}
			if !strings.HasPrefix(d.StatusLabel, "Blocked") {
				t.Fatalf("Drives[%d] StatusLabel = %q, want Blocked prefix", i, d.StatusLabel)
			}
			if len(d.BlockReasons) == 0 {
				t.Fatalf("Drives[%d] BlockReasons should not be empty", i)
			}
		}
	})

	t.Run("enumeration_error_blocks_all_drives", func(t *testing.T) {
		topo := TopologySnapshot{
			EnumerationErr: errors.New("FindFirstVolume failed"),
		}

		got := Evaluate(baseDrives, topo)

		if got.GlobalBlockReason == "" {
			t.Fatalf("GlobalBlockReason is empty on EnumerationErr, want non-empty")
		}
		for i, d := range got.Drives {
			if d.Eligibility != discovery.Blocked {
				t.Fatalf("Drives[%d] Eligibility = %q, want %q", i, d.Eligibility, discovery.Blocked)
			}
			if len(d.BlockReasons) == 0 {
				t.Fatalf("Drives[%d] BlockReasons should not be empty", i)
			}
		}
	})

	t.Run("non_benign_zero_extent_volume_blocks_all_drives", func(t *testing.T) {
		topo := TopologySnapshot{
			VolumeExtents: []VolumeExtent{
				{VolumeGUID: `\\?\Volume{0000}\`, MountPoint: `Y:\`, DiskNumbers: nil, BenignNonDisk: false, Err: nil},
			},
		}

		got := Evaluate(baseDrives, topo)

		if got.GlobalBlockReason == "" {
			t.Fatalf("GlobalBlockReason is empty for non-benign 0-extent volume, want fail-closed")
		}
		for i, d := range got.Drives {
			if d.Eligibility != discovery.Blocked {
				t.Fatalf("Drives[%d] Eligibility = %q, want %q", i, d.Eligibility, discovery.Blocked)
			}
		}
	})
}

func TestEvaluate_BenignOpticalVolumeErrorDoesNotBlockAllDrives(t *testing.T) {
	drives := []discovery.DriveInfo{
		makeEligibleHDD(1, "Clean HDD", "CLEAN-1111"),
		makeEligibleNVMe(2, "Clean NVMe", "CLEAN-2222"),
	}

	topo := TopologySnapshot{
		VolumeExtents: []VolumeExtent{
			{VolumeGUID: `\\?\Volume{cdrom}\`, MountPoint: `D:\`, BenignNonDisk: true, Err: errors.New("not ready")},
			{VolumeGUID: `\\?\Volume{hdd}\`, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
		},
	}

	got := Evaluate(drives, topo)

	if got.GlobalBlockReason != "" {
		t.Fatalf("GlobalBlockReason = %q, want empty for benign optical volume error", got.GlobalBlockReason)
	}
	if got.MappedVolumeCount != 1 {
		t.Fatalf("MappedVolumeCount = %d, want 1", got.MappedVolumeCount)
	}
	if got.Drives[0].Eligibility != discovery.EligibleOverwrite {
		t.Fatalf("Disk 1 Eligibility = %q, want %q", got.Drives[0].Eligibility, discovery.EligibleOverwrite)
	}
	if got.Drives[1].Eligibility != discovery.EligibleNativeSanitize {
		t.Fatalf("Disk 2 Eligibility = %q, want %q", got.Drives[1].Eligibility, discovery.EligibleNativeSanitize)
	}
}

func TestEvaluate_StorageSpacesOrDynamicDiskProtected(t *testing.T) {
	d3Eligible := makeEligibleHDD(3, "Dynamic Member HDD", "DYN-3333")
	d3SpacesFromDiscovery := discovery.DriveInfo{
		DiskNumber:  4,
		DevicePath:  `\\.\PHYSICALDRIVE4`,
		Eligibility: discovery.Blocked,
		StatusLabel: "Blocked · storage spaces",
		BlockReasons: []string{
			"Storage Spaces virtual/pool disk cannot be directly wiped",
		},
	}
	d5Clean := makeEligibleHDD(5, "Clean HDD", "CLEAN-5555")

	topo := TopologySnapshot{
		DynamicOrPoolDisks: map[uint32]string{
			3: "Dynamic disk (LDM)",
			4: "Storage Spaces virtual disk",
		},
	}

	got := Evaluate([]discovery.DriveInfo{d3Eligible, d3SpacesFromDiscovery, d5Clean}, topo)

	if got.GlobalBlockReason != "" {
		t.Fatalf("GlobalBlockReason = %q, want empty", got.GlobalBlockReason)
	}
	if got.Drives[0].Eligibility != discovery.Protected {
		t.Fatalf("Disk 3 Eligibility = %q, want %q", got.Drives[0].Eligibility, discovery.Protected)
	}
	if !strings.HasPrefix(got.Drives[0].StatusLabel, "Protected") {
		t.Fatalf("Disk 3 StatusLabel = %q, want Protected prefix", got.Drives[0].StatusLabel)
	}
	if got.Drives[1].Eligibility != discovery.Protected {
		t.Fatalf("Disk 4 Eligibility = %q, want %q", got.Drives[1].Eligibility, discovery.Protected)
	}
	if got.Drives[2].Eligibility != discovery.EligibleOverwrite {
		t.Fatalf("Disk 5 Eligibility = %q, want %q", got.Drives[2].Eligibility, discovery.EligibleOverwrite)
	}
}

func TestEvaluate_PreservesDiscoveryBlockAndDoesNotMutateInputs(t *testing.T) {
	blocked := discovery.DriveInfo{
		DiskNumber:   1,
		DevicePath:   `\\.\PHYSICALDRIVE1`,
		Eligibility:  discovery.Blocked,
		StatusLabel:  "Blocked · unknown media",
		BlockReasons: []string{"Media type is unknown"},
	}
	clean := makeEligibleHDD(2, "Clean HDD", "CLEAN-2222")
	inputs := []discovery.DriveInfo{blocked, clean}

	got := Evaluate(inputs, TopologySnapshot{
		ForeignOSDisks: map[uint32][]string{
			2: {"Recovery"},
		},
	})

	if got.Drives[0].Eligibility != discovery.Blocked || got.Drives[0].StatusLabel != "Blocked · unknown media" {
		t.Fatalf("existing discovery block mutated: %+v", got.Drives[0])
	}
	if len(inputs[1].ForeignOSPartitions) != 0 {
		t.Fatalf("Evaluate mutated caller's input slice: %v", inputs[1].ForeignOSPartitions)
	}
	if len(got.Drives[1].ForeignOSPartitions) != 1 || got.Drives[1].ForeignOSPartitions[0] != "Recovery" {
		t.Fatalf("got.Drives[1].ForeignOSPartitions = %v, want [Recovery]", got.Drives[1].ForeignOSPartitions)
	}

	// Compile-time check for TopologySource constructor signature.
	var _ TopologySource = NewWindowsTopologySource()
	_ = context.Background()
}

func TestWindowsSources_IsBenignVolumeError(t *testing.T) {
	if !isBenignVolumeError(windows.DRIVE_CDROM, windows.ERROR_NOT_READY) {
		t.Fatalf("DRIVE_CDROM + ERROR_NOT_READY should be benign")
	}
	if !isBenignVolumeError(windows.DRIVE_CDROM, windows.ERROR_INVALID_FUNCTION) {
		t.Fatalf("DRIVE_CDROM + ERROR_INVALID_FUNCTION should be benign")
	}
	if !isBenignVolumeError(windows.DRIVE_REMOVABLE, windows.ERROR_NOT_READY) {
		t.Fatalf("DRIVE_REMOVABLE + ERROR_NOT_READY should be benign")
	}
	if !isBenignVolumeError(windows.DRIVE_REMOVABLE, windows.ERROR_INVALID_FUNCTION) {
		t.Fatalf("DRIVE_REMOVABLE + ERROR_INVALID_FUNCTION should be benign")
	}
	if isBenignVolumeError(windows.DRIVE_FIXED, windows.ERROR_NOT_READY) {
		t.Fatalf("DRIVE_FIXED + ERROR_NOT_READY must NOT be benign")
	}
	if isBenignVolumeError(windows.DRIVE_REMOVABLE, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("DRIVE_REMOVABLE + ERROR_ACCESS_DENIED must NOT be benign")
	}
}

func TestWindowsSources_ParseVolumeDiskExtents(t *testing.T) {
	// Single extent on Disk 2
	single := make([]byte, 32)
	binary.LittleEndian.PutUint32(single[0:4], 1)
	binary.LittleEndian.PutUint32(single[8:12], 2)
	disks, err := parseVolumeDiskExtents(single)
	if err != nil || len(disks) != 1 || disks[0] != 2 {
		t.Fatalf("single extent got (%v, %v), want ([2], nil)", disks, err)
	}

	// Two extents spanning Disk 1 and Disk 3
	spanned := make([]byte, 8+2*24)
	binary.LittleEndian.PutUint32(spanned[0:4], 2)
	binary.LittleEndian.PutUint32(spanned[8:12], 1)
	binary.LittleEndian.PutUint32(spanned[32:36], 3)
	disks, err = parseVolumeDiskExtents(spanned)
	if err != nil || len(disks) != 2 || disks[0] != 1 || disks[1] != 3 {
		t.Fatalf("spanned extents got (%v, %v), want ([1 3], nil)", disks, err)
	}

	// Zero extents must fail closed
	zero := make([]byte, 32)
	if _, err := parseVolumeDiskExtents(zero); err == nil {
		t.Fatalf("0 extents must return error")
	}

	// Truncated buffer must fail closed
	if _, err := parseVolumeDiskExtents(spanned[:40]); err == nil {
		t.Fatalf("truncated buffer must return error")
	}
}

func TestWindowsSources_ParseReAgentXML(t *testing.T) {
	enabledGPT := []byte(`<?xml version="1.0" encoding="utf-8"?>
<WindowsRE version="2.0">
  <WinreBCD id="{11111111-1111-1111-1111-111111111111}"/>
  <WinreLocation path="\Recovery\WindowsRE" id="0" offset="255325110272" guid="{1C0DD982-7F09-4700-91CC-D022CD0FC638}"/>
  <InstallState state="1"/>
</WindowsRE>`)

	loc, active, err := parseReAgentXML(enabledGPT)
	if err != nil {
		t.Fatalf("parseReAgentXML(enabledGPT) error = %v", err)
	}
	if !active {
		t.Fatalf("active = false, want true")
	}
	if normalizeGUID(loc.GUID) != "1C0DD982-7F09-4700-91CC-D022CD0FC638" || loc.Offset != 255325110272 {
		t.Fatalf("parsed loc = %+v", loc)
	}

	disabled := []byte(`<?xml version="1.0" encoding="utf-8"?>
<WindowsRE version="2.0">
  <WinreLocation path="" id="0" offset="0" guid="{00000000-0000-0000-0000-000000000000}"/>
  <InstallState state="0"/>
</WindowsRE>`)

	_, activeDisabled, err := parseReAgentXML(disabled)
	if err != nil {
		t.Fatalf("parseReAgentXML(disabled) error = %v", err)
	}
	if activeDisabled {
		t.Fatalf("disabled ReAgent.xml should report active = false")
	}

	enabledMBR := []byte(`<?xml version="1.0" encoding="utf-8"?>
<WindowsRE version="2.0">
  <WinreLocation path="\Recovery\WindowsRE" id="305419896" offset="1048576" guid="{00000000-0000-0000-0000-000000000000}"/>
  <InstallState state="1"/>
</WindowsRE>`)

	locMBR, activeMBR, err := parseReAgentXML(enabledMBR)
	if err != nil || !activeMBR || locMBR.ID != "305419896" || locMBR.Offset != 1048576 {
		t.Fatalf("parseReAgentXML(enabledMBR) = (%+v, %v, %v)", locMBR, activeMBR, err)
	}
}

func TestWindowsSources_ParseVolumeTargetSpec(t *testing.T) {
	ntDev, fsPath := parseVolumeTargetSpec(`\Device\HarddiskVolume1`)
	if ntDev != `\Device\HarddiskVolume1` || fsPath != "" {
		t.Fatalf("got (%q, %q), want (\\Device\\HarddiskVolume1, \"\")", ntDev, fsPath)
	}

	ntDev, fsPath = parseVolumeTargetSpec(`\Device\HarddiskVolume3\pagefile.sys`)
	if ntDev != `\Device\HarddiskVolume3` || fsPath != "" {
		t.Fatalf("got (%q, %q), want (\\Device\\HarddiskVolume3, \"\")", ntDev, fsPath)
	}

	ntDev, fsPath = parseVolumeTargetSpec(`\??\D:\pagefile.sys`)
	if ntDev != "" || fsPath != `D:\pagefile.sys` {
		t.Fatalf("got (%q, %q), want (\"\", D:\\pagefile.sys)", ntDev, fsPath)
	}

	ntDev, fsPath = parseVolumeTargetSpec(`C:\Windows\MEMORY.DMP`)
	if ntDev != "" || fsPath != `C:\Windows\MEMORY.DMP` {
		t.Fatalf("got (%q, %q), want (\"\", C:\\Windows\\MEMORY.DMP)", ntDev, fsPath)
	}

	ntDev, fsPath = parseVolumeTargetSpec(`C:\pagefile.sys 4096 8192`)
	if ntDev != "" || fsPath != `C:\pagefile.sys` {
		t.Fatalf("got (%q, %q), want (\"\", C:\\pagefile.sys)", ntDev, fsPath)
	}

	ntDev, fsPath = parseVolumeTargetSpec(`\??\HarddiskVolume3\pagefile.sys`)
	if ntDev != `\Device\HarddiskVolume3` || fsPath != "" {
		t.Fatalf("got (%q, %q), want (\\Device\\HarddiskVolume3, \"\")", ntDev, fsPath)
	}

	ntDev, fsPath = parseVolumeTargetSpec(`\??\Volume{11111111-1111-1111-1111-111111111111}\pagefile.sys`)
	if ntDev != "" || fsPath != `\\?\Volume{11111111-1111-1111-1111-111111111111}\` {
		t.Fatalf("got (%q, %q), want (\"\", \\\\?\\Volume{11111111-1111-1111-1111-111111111111}\\)", ntDev, fsPath)
	}

	ntDev, fsPath = parseVolumeTargetSpec(`\\?\Volume{11111111-1111-1111-1111-111111111111}\pagefile.sys`)
	if ntDev != "" || fsPath != `\\?\Volume{11111111-1111-1111-1111-111111111111}\` {
		t.Fatalf("win32 volume subpath got (%q, %q), want (\"\", \\\\?\\Volume{11111111-1111-1111-1111-111111111111}\\)", ntDev, fsPath)
	}

	ntDev, fsPath = parseVolumeTargetSpec(`\\?\Volume{11111111-1111-1111-1111-111111111111}`)
	if ntDev != "" || fsPath != `\\?\Volume{11111111-1111-1111-1111-111111111111}\` {
		t.Fatalf("win32 volume without slash got (%q, %q)", ntDev, fsPath)
	}

	ntDev, fsPath = parseVolumeTargetSpec(`\??\GLOBALROOT\Device\HarddiskVolume3\pagefile.sys`)
	if ntDev != `\Device\HarddiskVolume3` || fsPath != "" {
		t.Fatalf("\\??\\GLOBALROOT got (%q, %q), want (\\Device\\HarddiskVolume3, \"\")", ntDev, fsPath)
	}

	ntDev, fsPath = parseVolumeTargetSpec(`\\?\GLOBALROOT\Device\HarddiskVolume1`)
	if ntDev != `\Device\HarddiskVolume1` || fsPath != "" {
		t.Fatalf("\\\\?\\GLOBALROOT got (%q, %q), want (\\Device\\HarddiskVolume1, \"\")", ntDev, fsPath)
	}

	ntDev, fsPath = parseVolumeTargetSpec(`\\?\GLOBALROOT\??\Volume{11111111-1111-1111-1111-111111111111}\MEMORY.DMP`)
	if ntDev != "" || fsPath != `\\?\Volume{11111111-1111-1111-1111-111111111111}\` {
		t.Fatalf("nested GLOBALROOT volume got (%q, %q)", ntDev, fsPath)
	}

	ntDev, fsPath = parseVolumeTargetSpec(`\\?\C:\pagefile.sys`)
	if ntDev != "" || fsPath != `C:\pagefile.sys` {
		t.Fatalf("win32 drive path got (%q, %q), want (\"\", C:\\pagefile.sys)", ntDev, fsPath)
	}
}

func TestWindowsSources_ReadCrashDumpTargetsFailClosed(t *testing.T) {
	t.Run("crash_dump_enabled_registry_error_records_issue", func(t *testing.T) {
		snap := TopologySnapshot{HiberOrDumpDisks: make(map[uint32]string)}
		var issues []error
		readCrashDumpTargetsWith(
			&snap,
			func(string) (uint64, bool, error) { return 0, false, errors.New("reg read denied") },
			func(string) (string, bool, error) { return "", false, nil },
			func(string) ([]uint32, error) { return nil, nil },
			func(err error) { issues = append(issues, err) },
		)
		if len(issues) != 1 || !strings.Contains(issues[0].Error(), "CrashDumpEnabled") {
			t.Fatalf("issues = %v, want CrashDumpEnabled error", issues)
		}
	})

	t.Run("crash_dump_disabled_skips_targets", func(t *testing.T) {
		snap := TopologySnapshot{HiberOrDumpDisks: make(map[uint32]string)}
		var issues []error
		calledTargetRead := false
		readCrashDumpTargetsWith(
			&snap,
			func(string) (uint64, bool, error) { return 0, true, nil },
			func(string) (string, bool, error) {
				calledTargetRead = true
				return "", false, errors.New("should not read")
			},
			func(string) ([]uint32, error) { return nil, nil },
			func(err error) { issues = append(issues, err) },
		)
		if calledTargetRead || len(issues) != 0 {
			t.Fatalf("calledTargetRead=%v issues=%v, want false and empty", calledTargetRead, issues)
		}
	})

	t.Run("dumpfile_read_error_and_unresolved_dedicated_dump_record_issues", func(t *testing.T) {
		snap := TopologySnapshot{HiberOrDumpDisks: make(map[uint32]string)}
		var issues []error
		readCrashDumpTargetsWith(
			&snap,
			func(string) (uint64, bool, error) { return 7, true, nil },
			func(name string) (string, bool, error) {
				if name == "DumpFile" {
					return "", false, errors.New("corrupt REG_EXPAND_SZ")
				}
				return `D:\dedicateddump.sys`, true, nil
			},
			func(spec string) ([]uint32, error) {
				return nil, errors.New("volume unmapped")
			},
			func(err error) { issues = append(issues, err) },
		)
		if len(issues) != 2 {
			t.Fatalf("len(issues) = %d (%v), want 2", len(issues), issues)
		}
	})

	t.Run("absent_values_and_resolved_dumpfile_succeed", func(t *testing.T) {
		snap := TopologySnapshot{HiberOrDumpDisks: make(map[uint32]string)}
		var issues []error
		readCrashDumpTargetsWith(
			&snap,
			func(string) (uint64, bool, error) { return 0, false, nil },
			func(name string) (string, bool, error) {
				if name == "DumpFile" {
					return `E:\MEMORY.DMP`, true, nil
				}
				return "", false, nil
			},
			func(spec string) ([]uint32, error) { return []uint32{2}, nil },
			func(err error) { issues = append(issues, err) },
		)
		if len(issues) != 0 {
			t.Fatalf("unexpected issues: %v", issues)
		}
		if _, ok := snap.HiberOrDumpDisks[2]; !ok {
			t.Fatalf("Disk 2 not marked in HiberOrDumpDisks: %v", snap.HiberOrDumpDisks)
		}
	})
}

func TestWindowsSources_MatchWinRELedgerDuplicateGPTGUID(t *testing.T) {
	const dupGUID = "1C0DD982-7F09-4700-91CC-D022CD0FC638"

	t.Run("duplicate_disk_guid_narrows_by_offset_without_overwriting_disk0", func(t *testing.T) {
		wmi := &wmiTopologyResult{
			diskGUIDToNum: map[string][]uint32{
				dupGUID: {0, 2}, // Cloned foreign GPT disk 2 appended after active OS disk 0
			},
			partOffsets: map[uint32]map[uint64]struct{}{
				0: {255325110272: {}},
				2: {1048576: {}},
			},
		}
		got := matchWinRELedger(winRELocation{
			Path:   `\Recovery\WindowsRE`,
			Offset: 255325110272,
			GUID:   "{" + dupGUID + "}",
		}, wmi)
		if len(got) != 1 || got[0] != 0 {
			t.Fatalf("got %v, want [0]", got)
		}
	})

	t.Run("duplicate_partition_guid_with_identical_offset_protects_all_candidates", func(t *testing.T) {
		wmi := &wmiTopologyResult{
			partGUIDToDisk: map[string][]uint32{
				dupGUID: {0, 2},
			},
			partOffsets: map[uint32]map[uint64]struct{}{
				0: {255325110272: {}},
				2: {255325110272: {}},
			},
		}
		got := matchWinRELedger(winRELocation{
			Path:   `\Recovery\WindowsRE`,
			Offset: 255325110272,
			GUID:   "{" + dupGUID + "}",
		}, wmi)
		if len(got) != 2 || got[0] != 0 || got[1] != 2 {
			t.Fatalf("got %v, want [0 2]", got)
		}
	})
}

func TestWindowsSources_ClassifyVolumeDriveTypeUnletteredOptical(t *testing.T) {
	volGUID := `\\?\Volume{55555555-5555-5555-5555-555555555555}\`

	dt := classifyVolumeDriveType(
		volGUID,
		nil,
		func(string) uint32 { return windows.DRIVE_NO_ROOT_DIR },
		func(string) []string { return []string{`\Device\CdRom0`} },
	)
	if dt != windows.DRIVE_CDROM {
		t.Fatalf("unlettered optical driveType = %d, want DRIVE_CDROM (%d)", dt, windows.DRIVE_CDROM)
	}
	if !isBenignVolumeError(dt, windows.ERROR_NOT_READY) {
		t.Fatalf("unlettered CdRom0 error should classify as benign")
	}

	dtFixedUnknown := classifyVolumeDriveType(
		volGUID,
		nil,
		func(string) uint32 { return windows.DRIVE_NO_ROOT_DIR },
		func(string) []string { return []string{`\Device\HarddiskVolume4`} },
	)
	if dtFixedUnknown != windows.DRIVE_UNKNOWN {
		t.Fatalf("unlettered HarddiskVolume4 driveType = %d, want DRIVE_UNKNOWN", dtFixedUnknown)
	}
	if isBenignVolumeError(dtFixedUnknown, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("unlettered HarddiskVolume4 error must NOT classify as benign")
	}
}

func TestWindowsSources_VariantArrayHelpers(t *testing.T) {
	if got := stringsFromVariantValues(nil); got != nil {
		t.Fatalf("stringsFromVariantValues(nil) = %v, want nil", got)
	}
	strs := stringsFromVariantValues([]any{`C:\`, 123, nil, `\\?\Volume{abc}\`})
	if len(strs) != 2 || strs[0] != `C:\` || strs[1] != `\\?\Volume{abc}\` {
		t.Fatalf("stringsFromVariantValues = %v", strs)
	}

	codes := uint16sFromVariantValues([]any{uint16(2), int32(5), "invalid", int16(-1), uint64(70000)})
	if len(codes) != 2 || codes[0] != 2 || codes[1] != 5 {
		t.Fatalf("uint16sFromVariantValues = %v, want [2 5]", codes)
	}
}

func TestWindowsSources_BusRAIDProtectedAndReAgentZeroDiskDiagnostic(t *testing.T) {
	reason, protected := classifyDynamicOrPoolBusType(busTypeRAID)
	if !protected || reason != "RAID array whose underlying physical members cannot be safely resolved" {
		t.Fatalf("classifyDynamicOrPoolBusType(busTypeRAID) = (%q, %v)", reason, protected)
	}

	raidDrive := makeEligibleHDD(2, "RAID Array", "RAID-2222")
	raidDrive.Identity.Bus = discovery.BusRAID
	res := Evaluate([]discovery.DriveInfo{raidDrive}, TopologySnapshot{
		DynamicOrPoolDisks: map[uint32]string{2: reason},
	})
	if res.Drives[0].Eligibility != discovery.Protected {
		t.Fatalf("RAID drive Eligibility = %q, want %q", res.Drives[0].Eligibility, discovery.Protected)
	}
	if !strings.Contains(strings.Join(res.Drives[0].BlockReasons, "; "), reason) {
		t.Fatalf("RAID drive BlockReasons = %v, want %q", res.Drives[0].BlockReasons, reason)
	}

	// Active ReAgent.xml matching 0 disks must record a fail-closed enumeration issue.
	enabledXML := []byte(`<?xml version="1.0" encoding="utf-8"?>
<WindowsRE version="2.0">
  <WinreLocation path="\Recovery\WindowsRE" id="0" offset="255325110272" guid="{1C0DD982-7F09-4700-91CC-D022CD0FC638}"/>
  <InstallState state="1"/>
</WindowsRE>`)

	snapEmpty := TopologySnapshot{ActiveWinREDisks: make(map[uint32]string)}
	var issues []error
	applyReAgentWinRE(&snapEmpty, enabledXML, &wmiTopologyResult{}, func(err error) {
		issues = append(issues, err)
	})
	if len(issues) != 1 || !strings.Contains(issues[0].Error(), "active WinRE partition in ReAgent.xml could not be mapped to any physical disk") {
		t.Fatalf("expected active WinRE 0-disk diagnostic issue, got %v", issues)
	}
	snapEmpty.EnumerationErr = errors.Join(issues...)
	evalFailClosed := Evaluate([]discovery.DriveInfo{makeEligibleHDD(1, "Clean", "CLEAN-1")}, snapEmpty)
	if evalFailClosed.GlobalBlockReason == "" || evalFailClosed.Drives[0].Eligibility != discovery.Blocked {
		t.Fatalf("expected global fail-closed block on unmapped active WinRE, got %+v", evalFailClosed)
	}

	// Active ReAgent.xml matching disk 0 populates ActiveWinREDisks with 0 issues.
	snapMatched := TopologySnapshot{ActiveWinREDisks: make(map[uint32]string)}
	var matchedIssues []error
	applyReAgentWinRE(&snapMatched, enabledXML, &wmiTopologyResult{
		partGUIDToDisk: map[string][]uint32{"1C0DD982-7F09-4700-91CC-D022CD0FC638": {0}},
		partOffsets:    map[uint32]map[uint64]struct{}{0: {255325110272: {}}},
	}, func(err error) {
		matchedIssues = append(matchedIssues, err)
	})
	if len(matchedIssues) != 0 {
		t.Fatalf("unexpected issues when WinRE matched disk 0: %v", matchedIssues)
	}
	if _, ok := snapMatched.ActiveWinREDisks[0]; !ok {
		t.Fatalf("expected disk 0 in ActiveWinREDisks, got %v", snapMatched.ActiveWinREDisks)
	}

	// Sign-extended RPC_E_CHANGED_MODE on amd64 must match cleanly.
	if uninit, ok := classifyCOMInitCode(uintptr(0xFFFFFFFF80010106)); !ok || uninit {
		t.Fatalf("classifyCOMInitCode(0xFFFFFFFF80010106) = (%v, %v), want (false, true)", uninit, ok)
	}
}

//go:build windows

package systemguard

import (
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	ioctlVolumeGetVolumeDiskExtents uint32 = 0x00560000

	errorNoMediaInDrive windows.Errno = 1112

	hrSFalse         uintptr = 0x00000001
	hrRPCChangedMode uintptr = 0x80010106

	// MSFT_Disk.BusType values (STORAGE_BUS_TYPE).
	busTypeRAID              uint16 = 8
	busTypeVirtual           uint16 = 14
	busTypeFileBackedVirtual uint16 = 15
	busTypeStorageSpaces     uint16 = 16

	// MSFT_PhysicalDisk.CannotPoolReason values.
	cannotPoolInAPool        uint16 = 2
	cannotPoolInUseByCluster uint16 = 5

	gptTypeEFI         = "{C12A7328-F81F-11D2-BA4B-00A0C93EC93B}"
	gptTypeRecovery    = "{DE94BBA4-06D1-4D40-A16A-BFD50179D6AC}"
	gptTypeLDMMetadata = "{5808C8AA-7E8F-42E0-85D2-E1E90434CFB3}"
	gptTypeLDMData     = "{AF9B60A0-1431-4F62-BC68-3311714A69AD}"

	mbrTypeRecovery uint16 = 0x27
	mbrTypeLDM      uint16 = 0x42
)

type windowsTopologySource struct{}

// NewWindowsTopologySource returns a TopologySource backed by Windows volume
// enumeration, Storage WMI, registry runtime state, and WinRE configuration.
func NewWindowsTopologySource() TopologySource {
	return &windowsTopologySource{}
}

// EnumerateVolumeExtents enumerates every Windows volume via FindFirstVolumeW/
// FindNextVolumeW and resolves its physical disk extents via
// IOCTL_VOLUME_GET_VOLUME_DISK_EXTENTS.
func EnumerateVolumeExtents() ([]VolumeExtent, error) {
	buf := make([]uint16, 512)
	findHandle, err := windows.FindFirstVolume(&buf[0], uint32(len(buf)))
	if err != nil {
		return nil, fmt.Errorf("FindFirstVolume: %w", err)
	}
	defer windows.FindVolumeClose(findHandle)

	var extents []VolumeExtent
	for {
		volGUID := windows.UTF16ToString(buf)
		mountPoints, _ := getVolumeMountPoints(volGUID)
		mountLabel := strings.Join(mountPoints, ", ")
		driveType := resolveVolumeDriveType(volGUID, mountPoints)

		devicePath := strings.TrimRight(volGUID, `\`)
		diskNumbers, ioctlErr := queryVolumeDiskExtents(devicePath)
		benign := false
		if ioctlErr != nil {
			benign = isBenignVolumeError(driveType, ioctlErr)
		} else if driveType == windows.DRIVE_CDROM {
			benign = true
		}

		extents = append(extents, VolumeExtent{
			VolumeGUID:    volGUID,
			MountPoint:    mountLabel,
			DiskNumbers:   diskNumbers,
			BenignNonDisk: benign,
			Err:           ioctlErr,
		})

		nextErr := windows.FindNextVolume(findHandle, &buf[0], uint32(len(buf)))
		if nextErr != nil {
			if errors.Is(nextErr, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return nil, fmt.Errorf("FindNextVolume: %w", nextErr)
		}
	}
	return extents, nil
}

func (s *windowsTopologySource) Snapshot(ctx context.Context) (TopologySnapshot, error) {
	if err := ctx.Err(); err != nil {
		return TopologySnapshot{}, err
	}

	snap := TopologySnapshot{
		ActiveOSDisks:      make(map[uint32]string),
		ActiveBootDisks:    make(map[uint32]string),
		ActiveWinREDisks:   make(map[uint32]string),
		PagefileDisks:      make(map[uint32]string),
		HiberOrDumpDisks:   make(map[uint32]string),
		DynamicOrPoolDisks: make(map[uint32]string),
		ForeignOSDisks:     make(map[uint32][]string),
	}

	var enumIssues []error
	recordIssue := func(err error) {
		if err != nil {
			enumIssues = append(enumIssues, err)
		}
	}

	extents, extErr := EnumerateVolumeExtents()
	if extErr != nil {
		recordIssue(extErr)
		snap.EnumerationErr = errors.Join(enumIssues...)
		return snap, nil
	}
	snap.VolumeExtents = extents

	guidToDisks := make(map[string][]uint32)
	mountToDisks := make(map[string][]uint32)
	ntDeviceToDisks := make(map[string][]uint32)
	spannedDisks := make(map[uint32]struct{})

	for _, ext := range extents {
		if ext.Err == nil && !ext.BenignNonDisk && len(ext.DiskNumbers) > 0 {
			snap.TotalMappedVolumes++
		}
		if ext.Err != nil || len(ext.DiskNumbers) == 0 {
			continue
		}
		if len(uniqueSortedUint32s(ext.DiskNumbers)) > 1 {
			for _, dn := range ext.DiskNumbers {
				spannedDisks[dn] = struct{}{}
			}
		}
		if normGUID := normalizeVolumeLookupKey(ext.VolumeGUID); normGUID != "" {
			guidToDisks[normGUID] = ext.DiskNumbers
		}
		for _, mp := range strings.Split(ext.MountPoint, ", ") {
			if normMP := normalizeVolumeLookupKey(mp); normMP != "" {
				mountToDisks[normMP] = ext.DiskNumbers
			}
		}
		for _, ntDev := range queryVolumeNTDevices(ext.VolumeGUID) {
			ntDeviceToDisks[strings.ToUpper(ntDev)] = ext.DiskNumbers
		}
	}

	// 1. Active Windows OS directory -> volume GUID -> physical disks.
	sysWinDir, winDirErr := windows.GetSystemWindowsDirectory()
	if winDirErr != nil {
		recordIssue(fmt.Errorf("GetSystemWindowsDirectory: %w", winDirErr))
	} else {
		osMount, osVolGUID, osVolErr := resolvePathToVolumeGUID(sysWinDir)
		if osVolErr != nil {
			recordIssue(fmt.Errorf("resolve active OS volume for %s: %w", sysWinDir, osVolErr))
		} else {
			osDisks := guidToDisks[normalizeVolumeLookupKey(osVolGUID)]
			if len(osDisks) == 0 {
				var qErr error
				osDisks, qErr = queryVolumeDiskExtents(strings.TrimRight(osVolGUID, `\`))
				if qErr != nil {
					recordIssue(fmt.Errorf("query active OS volume %s extents: %w", osVolGUID, qErr))
				}
			}
			if len(osDisks) == 0 && winDirErr == nil {
				recordIssue(fmt.Errorf("active OS volume %s mapped to 0 disks", osVolGUID))
			}
			for _, dn := range osDisks {
				snap.ActiveOSDisks[dn] = fmt.Sprintf("Windows directory %s (%s)", sysWinDir, osMount)
			}

			// Check active hibernation file on OS drive.
			if osMount != "" {
				hiberPath := filepath.Join(osMount, "hiberfil.sys")
				if fileExistsIncludingLocked(hiberPath) {
					for _, dn := range osDisks {
						snap.HiberOrDumpDisks[dn] = fmt.Sprintf("Active hibernation file (%s)", hiberPath)
					}
				}
			}
		}
	}

	// 2. Registry boot, pagefile, and crash dump targets.
	if sysPart, ok, err := readRegistryString(registry.LOCAL_MACHINE, `SYSTEM\Setup`, "SystemPartition"); err != nil {
		recordIssue(fmt.Errorf("read HKLM\\SYSTEM\\Setup\\SystemPartition: %w", err))
	} else if ok && strings.TrimSpace(sysPart) != "" {
		disks, resErr := resolveTargetSpecToDisks(sysPart, guidToDisks, ntDeviceToDisks, mountToDisks)
		if resErr != nil {
			recordIssue(fmt.Errorf("resolve SystemPartition %q: %w", sysPart, resErr))
		}
		for _, dn := range disks {
			snap.ActiveBootDisks[dn] = fmt.Sprintf("Active firmware SystemPartition (%s)", sysPart)
		}
	}

	if pagefiles, ok, err := readRegistryMultiString(registry.LOCAL_MACHINE,
		`SYSTEM\CurrentControlSet\Control\Session Manager\Memory Management`, "ExistingPageFiles"); err != nil {
		recordIssue(fmt.Errorf("read ExistingPageFiles: %w", err))
	} else if ok {
		for _, rawPF := range pagefiles {
			trimmed := strings.TrimSpace(rawPF)
			if trimmed == "" || strings.HasPrefix(trimmed, `?\`) {
				continue
			}
			disks, resErr := resolveTargetSpecToDisks(trimmed, guidToDisks, ntDeviceToDisks, mountToDisks)
			if resErr != nil {
				recordIssue(fmt.Errorf("resolve active pagefile %q: %w", trimmed, resErr))
				continue
			}
			for _, dn := range disks {
				snap.PagefileDisks[dn] = fmt.Sprintf("Active pagefile (%s)", trimmed)
			}
		}
	}

	readCrashDumpTargets(&snap, guidToDisks, ntDeviceToDisks, mountToDisks, recordIssue)

	// 3. Storage WMI: MSFT_Disk, MSFT_PhysicalDisk, MSFT_Partition.
	wmiInfo, wmiErr := collectWMITopology(ctx)
	if wmiErr != nil {
		if ctx.Err() != nil {
			return TopologySnapshot{}, ctx.Err()
		}
		recordIssue(fmt.Errorf("query storage WMI topology: %w", wmiErr))
	} else {
		for dn, reason := range wmiInfo.activeOS {
			if _, exists := snap.ActiveOSDisks[dn]; !exists {
				snap.ActiveOSDisks[dn] = reason
			}
		}
		for dn, reason := range wmiInfo.activeBoot {
			if _, exists := snap.ActiveBootDisks[dn]; !exists {
				snap.ActiveBootDisks[dn] = reason
			}
		}
		for dn, reason := range wmiInfo.dynamicOrPool {
			snap.DynamicOrPoolDisks[dn] = reason
		}

		// 4. Active WinRE location from %SystemRoot%\System32\Recovery\ReAgent.xml.
		if sysWinDir != "" {
			reagentPath := filepath.Join(sysWinDir, "System32", "Recovery", "ReAgent.xml")
			winREData, readErr := os.ReadFile(reagentPath)
			if readErr != nil {
				if !errors.Is(readErr, os.ErrNotExist) {
					recordIssue(fmt.Errorf("read %s: %w", reagentPath, readErr))
				}
			} else {
				applyReAgentWinRE(&snap, winREData, wmiInfo, recordIssue)
			}
		}

		// Record non-active EFI / Recovery partitions ONLY on non-protected disks.
		for dn, roles := range wmiInfo.candidateForeign {
			if isDiskProtectedInSnapshot(dn, snap, spannedDisks) {
				continue
			}
			snap.ForeignOSDisks[dn] = appendUniqueStrings(nil, roles...)
		}
	}

	if len(enumIssues) > 0 {
		snap.EnumerationErr = errors.Join(enumIssues...)
	}
	return snap, nil
}

func isDiskProtectedInSnapshot(dn uint32, snap TopologySnapshot, spanned map[uint32]struct{}) bool {
	if _, ok := snap.ActiveOSDisks[dn]; ok {
		return true
	}
	if _, ok := snap.ActiveBootDisks[dn]; ok {
		return true
	}
	if _, ok := snap.ActiveWinREDisks[dn]; ok {
		return true
	}
	if _, ok := snap.PagefileDisks[dn]; ok {
		return true
	}
	if _, ok := snap.HiberOrDumpDisks[dn]; ok {
		return true
	}
	if _, ok := snap.DynamicOrPoolDisks[dn]; ok {
		return true
	}
	if _, ok := spanned[dn]; ok {
		return true
	}
	return false
}

type regUint64Reader func(name string) (uint64, bool, error)
type regStringReader func(name string) (string, bool, error)
type targetResolverFn func(rawSpec string) ([]uint32, error)

func readCrashDumpTargets(
	snap *TopologySnapshot,
	guidToDisks map[string][]uint32,
	ntDeviceToDisks map[string][]uint32,
	mountToDisks map[string][]uint32,
	recordIssue func(error),
) {
	const crashKey = `SYSTEM\CurrentControlSet\Control\CrashControl`
	readCrashDumpTargetsWith(
		snap,
		func(name string) (uint64, bool, error) {
			return readRegistryUint64(registry.LOCAL_MACHINE, crashKey, name)
		},
		func(name string) (string, bool, error) {
			return readRegistryExpandedString(registry.LOCAL_MACHINE, crashKey, name)
		},
		func(rawSpec string) ([]uint32, error) {
			return resolveTargetSpecToDisks(rawSpec, guidToDisks, ntDeviceToDisks, mountToDisks)
		},
		recordIssue,
	)
}

func readCrashDumpTargetsWith(
	snap *TopologySnapshot,
	readUint64 regUint64Reader,
	readExpanded regStringReader,
	resolveTarget targetResolverFn,
	recordIssue func(error),
) {
	const crashKey = `SYSTEM\CurrentControlSet\Control\CrashControl`
	enabled, ok, err := readUint64("CrashDumpEnabled")
	if err != nil {
		recordIssue(fmt.Errorf("read HKLM\\%s\\CrashDumpEnabled: %w", crashKey, err))
	} else if ok && enabled == 0 {
		return
	}

	for _, valueName := range []string{"DumpFile", "DedicatedDumpFile"} {
		rawPath, ok, err := readExpanded(valueName)
		if err != nil {
			recordIssue(fmt.Errorf("read HKLM\\%s\\%s: %w", crashKey, valueName, err))
			continue
		}
		if !ok || strings.TrimSpace(rawPath) == "" {
			continue
		}
		disks, resErr := resolveTarget(rawPath)
		if resErr != nil {
			recordIssue(fmt.Errorf("resolve crash dump target %s (%q): %w", valueName, rawPath, resErr))
			continue
		}
		for _, dn := range disks {
			snap.HiberOrDumpDisks[dn] = fmt.Sprintf("Crash dump target %s (%s)", valueName, rawPath)
		}
	}
}

func getVolumeMountPoints(volGUID string) ([]string, error) {
	volPtr, err := windows.UTF16PtrFromString(volGUID)
	if err != nil {
		return nil, err
	}

	buf := make([]uint16, 512)
	var needed uint32
	for attempt := 0; attempt < 3; attempt++ {
		err = windows.GetVolumePathNamesForVolumeName(volPtr, &buf[0], uint32(len(buf)), &needed)
		if err == nil {
			return decodeUTF16MultiString(buf), nil
		}
		if errors.Is(err, windows.ERROR_MORE_DATA) && needed > uint32(len(buf)) && needed <= 65536 {
			buf = make([]uint16, needed)
			continue
		}
		return nil, err
	}
	return nil, err
}

func decodeUTF16MultiString(buf []uint16) []string {
	var out []string
	start := 0
	for i := 0; i < len(buf); i++ {
		if buf[i] != 0 {
			continue
		}
		if i == start {
			break
		}
		out = append(out, string(utf16.Decode(buf[start:i])))
		start = i + 1
	}
	return out
}

func getDriveTypeByPath(path string) uint32 {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.DRIVE_UNKNOWN
	}
	return windows.GetDriveType(ptr)
}

func resolveVolumeDriveType(volGUID string, mountPoints []string) uint32 {
	return classifyVolumeDriveType(volGUID, mountPoints, getDriveTypeByPath, queryVolumeNTDevices)
}

func classifyVolumeDriveType(
	volGUID string,
	mountPoints []string,
	getDriveType func(string) uint32,
	queryNTDevices func(string) []string,
) uint32 {
	if getDriveType != nil {
		if dt := getDriveType(volGUID); dt != windows.DRIVE_UNKNOWN && dt != windows.DRIVE_NO_ROOT_DIR {
			return dt
		}
		for _, mp := range mountPoints {
			if !strings.HasSuffix(mp, `\`) {
				mp += `\`
			}
			if dt := getDriveType(mp); dt != windows.DRIVE_UNKNOWN && dt != windows.DRIVE_NO_ROOT_DIR {
				return dt
			}
		}
	}
	if queryNTDevices != nil {
		for _, dev := range queryNTDevices(volGUID) {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(dev)), `\device\cdrom`) {
				return windows.DRIVE_CDROM
			}
		}
	}
	return windows.DRIVE_UNKNOWN
}

func queryVolumeDiskExtents(devicePath string) ([]uint32, error) {
	trimmed := strings.TrimSpace(devicePath)
	if trimmed == "" {
		return nil, errors.New("empty volume device path")
	}
	pathPtr, err := windows.UTF16PtrFromString(trimmed)
	if err != nil {
		return nil, fmt.Errorf("encode volume path %q: %w", trimmed, err)
	}

	handle, err := windows.CreateFile(
		pathPtr,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(handle)

	buf := make([]byte, 32) // sizeof(VOLUME_DISK_EXTENTS) on x64 (1 extent)
	var returned uint32
	for attempt := 0; attempt < 4; attempt++ {
		returned = 0
		ioctlErr := windows.DeviceIoControl(
			handle,
			ioctlVolumeGetVolumeDiskExtents,
			nil,
			0,
			&buf[0],
			uint32(len(buf)),
			&returned,
			nil,
		)
		if ioctlErr == nil {
			return parseVolumeDiskExtents(buf[:returned])
		}
		if errors.Is(ioctlErr, windows.ERROR_MORE_DATA) && returned >= 4 {
			count := binary.LittleEndian.Uint32(buf[0:4])
			if count == 0 || count > 4096 {
				return nil, fmt.Errorf("invalid extent count %d", count)
			}
			needBytes := 8 + int(count)*24
			if needBytes <= len(buf) {
				return nil, ioctlErr
			}
			buf = make([]byte, needBytes)
			continue
		}
		return nil, ioctlErr
	}
	return nil, errors.New("IOCTL_VOLUME_GET_VOLUME_DISK_EXTENTS exceeded resize attempts")
}

func parseVolumeDiskExtents(buf []byte) ([]uint32, error) {
	if len(buf) < 8 {
		return nil, fmt.Errorf("short VOLUME_DISK_EXTENTS response (%d bytes)", len(buf))
	}
	count := binary.LittleEndian.Uint32(buf[0:4])
	if count == 0 {
		return nil, errors.New("volume reported 0 physical disk extents")
	}
	need := 8 + uint64(count)*24
	if uint64(len(buf)) < need {
		return nil, fmt.Errorf("truncated VOLUME_DISK_EXTENTS buffer: got %d bytes, need %d", len(buf), need)
	}

	disks := make([]uint32, 0, count)
	seen := make(map[uint32]struct{}, count)
	for i := uint32(0); i < count; i++ {
		off := 8 + int(i)*24
		dn := binary.LittleEndian.Uint32(buf[off : off+4])
		if _, ok := seen[dn]; !ok {
			seen[dn] = struct{}{}
			disks = append(disks, dn)
		}
	}
	return disks, nil
}

func isBenignVolumeError(driveType uint32, err error) bool {
	if err == nil {
		return false
	}
	switch driveType {
	case windows.DRIVE_CDROM:
		return true
	case windows.DRIVE_REMOVABLE:
		return errors.Is(err, windows.ERROR_NOT_READY) ||
			errors.Is(err, windows.ERROR_INVALID_FUNCTION) ||
			errors.Is(err, errorNoMediaInDrive)
	default:
		return false
	}
}

func queryVolumeNTDevices(volGUID string) []string {
	dosName := strings.TrimPrefix(strings.TrimRight(volGUID, `\`), `\\?\`)
	if dosName == "" {
		return nil
	}
	namePtr, err := windows.UTF16PtrFromString(dosName)
	if err != nil {
		return nil
	}
	buf := make([]uint16, 512)
	n, err := windows.QueryDosDevice(namePtr, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		return nil
	}
	if int(n) < len(buf) {
		buf = buf[:n]
	}
	return decodeUTF16MultiString(buf)
}

func resolvePathToVolumeGUID(path string) (mountPoint string, volGUID string, err error) {
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", "", err
	}
	mountBuf := make([]uint16, 512)
	if err := windows.GetVolumePathName(pathPtr, &mountBuf[0], uint32(len(mountBuf))); err != nil {
		return "", "", fmt.Errorf("GetVolumePathName(%q): %w", path, err)
	}
	mountPoint = windows.UTF16ToString(mountBuf)

	mountPtr, err := windows.UTF16PtrFromString(mountPoint)
	if err != nil {
		return mountPoint, "", err
	}
	guidBuf := make([]uint16, 128)
	if err := windows.GetVolumeNameForVolumeMountPoint(mountPtr, &guidBuf[0], uint32(len(guidBuf))); err != nil {
		return mountPoint, "", fmt.Errorf("GetVolumeNameForVolumeMountPoint(%q): %w", mountPoint, err)
	}
	return mountPoint, windows.UTF16ToString(guidBuf), nil
}

func resolveTargetSpecToDisks(
	rawSpec string,
	guidToDisks map[string][]uint32,
	ntDeviceToDisks map[string][]uint32,
	mountToDisks map[string][]uint32,
) ([]uint32, error) {
	ntDev, fsPath := parseVolumeTargetSpec(rawSpec)
	if ntDev != "" {
		if disks := ntDeviceToDisks[strings.ToUpper(ntDev)]; len(disks) > 0 {
			return disks, nil
		}
		disks, err := queryVolumeDiskExtents(`\\?\GLOBALROOT` + ntDev)
		if err != nil {
			return nil, err
		}
		return disks, nil
	}
	if fsPath == "" {
		return nil, fmt.Errorf("empty target path in %q", rawSpec)
	}
	if strings.HasPrefix(strings.ToLower(fsPath), `\\?\volume{`) {
		if disks := guidToDisks[normalizeVolumeLookupKey(fsPath)]; len(disks) > 0 {
			return disks, nil
		}
		return queryVolumeDiskExtents(strings.TrimRight(fsPath, `\`))
	}

	if _, volGUID, err := resolvePathToVolumeGUID(fsPath); err == nil {
		if disks := guidToDisks[normalizeVolumeLookupKey(volGUID)]; len(disks) > 0 {
			return disks, nil
		}
		if disks, qErr := queryVolumeDiskExtents(strings.TrimRight(volGUID, `\`)); qErr == nil && len(disks) > 0 {
			return disks, nil
		}
	}

	if vol := filepath.VolumeName(fsPath); vol != "" {
		root := vol + `\`
		if disks := mountToDisks[normalizeVolumeLookupKey(root)]; len(disks) > 0 {
			return disks, nil
		}
		if ptr, pErr := windows.UTF16PtrFromString(root); pErr == nil {
			guidBuf := make([]uint16, 128)
			if gErr := windows.GetVolumeNameForVolumeMountPoint(ptr, &guidBuf[0], uint32(len(guidBuf))); gErr == nil {
				volGUID := windows.UTF16ToString(guidBuf)
				if disks := guidToDisks[normalizeVolumeLookupKey(volGUID)]; len(disks) > 0 {
					return disks, nil
				}
				return queryVolumeDiskExtents(strings.TrimRight(volGUID, `\`))
			}
		}
	}

	return nil, fmt.Errorf("cannot map path %q to a physical disk", fsPath)
}

func parseVolumeTargetSpec(raw string) (ntDevice string, fsPath string) {
	s := strings.TrimSpace(strings.Trim(raw, `"`))
	if s == "" {
		return "", ""
	}

	// PagingFiles format may append "<minMB> <maxMB>"; strip two trailing integer fields if present.
	fields := strings.Fields(s)
	if len(fields) >= 3 {
		if _, err1 := strconv.ParseUint(fields[len(fields)-1], 10, 64); err1 == nil {
			if _, err2 := strconv.ParseUint(fields[len(fields)-2], 10, 64); err2 == nil {
				s = strings.Join(fields[:len(fields)-2], " ")
			}
		}
	}

	for pass := 0; pass < 3; pass++ {
		lower := strings.ToLower(s)
		switch {
		case strings.HasPrefix(lower, `\??\globalroot\`):
			s = s[len(`\??\globalroot`):]
		case strings.HasPrefix(lower, `\\?\globalroot\`):
			s = s[len(`\\?\globalroot`):]
		case strings.HasPrefix(s, `\??\`):
			s = s[len(`\??\`):]
		case strings.HasPrefix(s, `\\?\`):
			s = s[len(`\\?\`):]
		default:
			pass = 3
		}
	}

	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, `\device\`) {
		rest := s[len(`\device\`):]
		if idx := strings.IndexByte(rest, '\\'); idx >= 0 {
			return s[:len(`\device\`)+idx], ""
		}
		return s, ""
	}
	if strings.HasPrefix(lower, `harddiskvolume`) {
		if idx := strings.IndexByte(s, '\\'); idx >= 0 {
			return `\Device\` + s[:idx], ""
		}
		return `\Device\` + s, ""
	}
	if strings.HasPrefix(lower, `volume{`) {
		if idx := strings.IndexByte(s, '\\'); idx >= 0 {
			return "", `\\?\` + s[:idx+1]
		}
		return "", `\\?\` + s + `\`
	}

	return "", s
}

func normalizeVolumeLookupKey(s string) string {
	return strings.TrimRight(strings.ToUpper(strings.TrimSpace(s)), `\`)
}

func fileExistsIncludingLocked(path string) bool {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	_, err = windows.GetFileAttributes(ptr)
	if err == nil {
		return true
	}
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

func readRegistryString(root registry.Key, subkey string, name string) (string, bool, error) {
	k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	defer k.Close()

	val, _, err := k.GetStringValue(name)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return val, true, nil
}

func readRegistryExpandedString(root registry.Key, subkey string, name string) (string, bool, error) {
	val, ok, err := readRegistryString(root, subkey, name)
	if err != nil || !ok {
		return val, ok, err
	}
	if !strings.ContainsRune(val, '%') {
		return val, true, nil
	}
	expanded, expErr := registry.ExpandString(val)
	if expErr != nil {
		return val, true, nil
	}
	return expanded, true, nil
}

func readRegistryMultiString(root registry.Key, subkey string, name string) ([]string, bool, error) {
	k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer k.Close()

	vals, _, err := k.GetStringsValue(name)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return vals, true, nil
}

func readRegistryUint64(root registry.Key, subkey string, name string) (uint64, bool, error) {
	k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	defer k.Close()

	val, _, err := k.GetIntegerValue(name)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return val, true, nil
}

type winRELocation struct {
	Path   string
	ID     string
	Offset uint64
	GUID   string
}

type reAgentXMLDoc struct {
	WinreLocation struct {
		Path   string `xml:"path,attr"`
		ID     string `xml:"id,attr"`
		Offset string `xml:"offset,attr"`
		GUID   string `xml:"guid,attr"`
	} `xml:"WinreLocation"`
	InstallState *struct {
		State string `xml:"state,attr"`
	} `xml:"InstallState"`
}

func applyReAgentWinRE(snap *TopologySnapshot, data []byte, wmiInfo *wmiTopologyResult, recordIssue func(error)) {
	loc, active, parseErr := parseReAgentXML(data)
	if parseErr != nil {
		if recordIssue != nil {
			recordIssue(fmt.Errorf("parse ReAgent.xml: %w", parseErr))
		}
		return
	}
	if !active {
		return
	}
	winREDisks := matchWinRELedger(loc, wmiInfo)
	if len(winREDisks) == 0 {
		if recordIssue != nil {
			recordIssue(fmt.Errorf("active WinRE partition in ReAgent.xml could not be mapped to any physical disk"))
		}
		return
	}
	for _, dn := range winREDisks {
		snap.ActiveWinREDisks[dn] = fmt.Sprintf("Active WinRE (%s)", loc.Path)
	}
}

func parseReAgentXML(data []byte) (winRELocation, bool, error) {
	var doc reAgentXMLDoc
	if err := xml.Unmarshal(data, &doc); err != nil {
		return winRELocation{}, false, err
	}

	if doc.InstallState != nil && strings.TrimSpace(doc.InstallState.State) == "0" {
		return winRELocation{}, false, nil
	}

	path := strings.TrimSpace(doc.WinreLocation.Path)
	id := strings.TrimSpace(doc.WinreLocation.ID)
	guid := strings.TrimSpace(doc.WinreLocation.GUID)
	var offset uint64
	if rawOff := strings.TrimSpace(doc.WinreLocation.Offset); rawOff != "" {
		parsed, err := strconv.ParseUint(rawOff, 10, 64)
		if err != nil {
			return winRELocation{}, false, fmt.Errorf("invalid WinreLocation offset %q: %w", rawOff, err)
		}
		offset = parsed
	}

	loc := winRELocation{
		Path:   path,
		ID:     id,
		Offset: offset,
		GUID:   guid,
	}

	hasNonZeroGUID := normalizeGUID(guid) != "" && normalizeGUID(guid) != "00000000-0000-0000-0000-000000000000"
	active := path != "" && (hasNonZeroGUID || offset > 0 || (id != "" && id != "0"))
	return loc, active, nil
}

func matchWinRELedger(loc winRELocation, wmi *wmiTopologyResult) []uint32 {
	norm := normalizeGUID(loc.GUID)
	if norm != "" && norm != "00000000-0000-0000-0000-000000000000" {
		if candidates := wmi.diskGUIDToNum[norm]; len(candidates) > 0 {
			return narrowCandidatesByOffset(candidates, loc.Offset, wmi)
		}
		if candidates := wmi.partGUIDToDisk[norm]; len(candidates) > 0 {
			return narrowCandidatesByOffset(candidates, loc.Offset, wmi)
		}
	}

	if sigStr := strings.TrimSpace(loc.ID); sigStr != "" && sigStr != "0" {
		if sig, err := strconv.ParseUint(sigStr, 0, 32); err == nil && sig > 0 {
			if candidates := wmi.diskSigToNum[uint32(sig)]; len(candidates) > 0 {
				return narrowCandidatesByOffset(candidates, loc.Offset, wmi)
			}
		}
	}
	return nil
}

func narrowCandidatesByOffset(candidates []uint32, offset uint64, wmi *wmiTopologyResult) []uint32 {
	if len(candidates) == 0 {
		return nil
	}
	if offset > 0 {
		var matched []uint32
		for _, dn := range candidates {
			if wmi.hasPartitionOffset(dn, offset) {
				matched = append(matched, dn)
			}
		}
		if len(matched) > 0 {
			return uniqueSortedUint32s(matched)
		}
	}
	return uniqueSortedUint32s(candidates)
}

func normalizeGUID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "{")
	trimmed = strings.TrimSuffix(trimmed, "}")
	return strings.ToUpper(trimmed)
}

type wmiTopologyResult struct {
	activeOS         map[uint32]string
	activeBoot       map[uint32]string
	dynamicOrPool    map[uint32]string
	candidateForeign map[uint32][]string
	diskGUIDToNum    map[string][]uint32
	partGUIDToDisk   map[string][]uint32
	diskSigToNum     map[uint32][]uint32
	partOffsets      map[uint32]map[uint64]struct{}
}

func (w *wmiTopologyResult) hasPartitionOffset(dn uint32, offset uint64) bool {
	offs := w.partOffsets[dn]
	_, ok := offs[offset]
	return ok
}

func collectWMITopology(ctx context.Context) (*wmiTopologyResult, error) {
	res := &wmiTopologyResult{
		activeOS:         make(map[uint32]string),
		activeBoot:       make(map[uint32]string),
		dynamicOrPool:    make(map[uint32]string),
		candidateForeign: make(map[uint32][]string),
		diskGUIDToNum:    make(map[string][]uint32),
		partGUIDToDisk:   make(map[string][]uint32),
		diskSigToNum:     make(map[uint32][]uint32),
		partOffsets:      make(map[uint32]map[uint64]struct{}),
	}

	err := withCOM(func() error {
		unknown, err := oleutil.CreateObject("WbemScripting.SWbemLocator")
		if err != nil {
			return fmt.Errorf("create WbemScripting.SWbemLocator: %w", err)
		}
		defer unknown.Release()

		locator, err := unknown.QueryInterface(ole.IID_IDispatch)
		if err != nil {
			return fmt.Errorf("query SWbemLocator IDispatch: %w", err)
		}
		defer locator.Release()

		storageSvc, err := connectWMIService(locator, `root\Microsoft\Windows\Storage`)
		if err != nil {
			return err
		}
		defer storageSvc.Release()

		if err := execWMIQuery(ctx, storageSvc,
			"SELECT Number, Guid, Signature, BusType, IsSystem, IsBoot, IsClustered FROM MSFT_Disk",
			func(item *ole.IDispatch) error {
				num, ok := wmiGetUint32(item, "Number")
				if !ok {
					return nil
				}
				if guid, ok := wmiGetString(item, "Guid"); ok {
					if norm := normalizeGUID(guid); norm != "" && norm != "00000000-0000-0000-0000-000000000000" {
						res.diskGUIDToNum[norm] = append(res.diskGUIDToNum[norm], num)
					}
				}
				if sig, ok := wmiGetUint32(item, "Signature"); ok && sig != 0 {
					res.diskSigToNum[sig] = append(res.diskSigToNum[sig], num)
				}
				if isSys, ok := wmiGetBool(item, "IsSystem"); ok && isSys {
					res.activeBoot[num] = "System/EFI partition host (MSFT_Disk.IsSystem)"
				}
				if isBoot, ok := wmiGetBool(item, "IsBoot"); ok && isBoot {
					res.activeOS[num] = "Active boot OS host (MSFT_Disk.IsBoot)"
				}
				if isClustered, ok := wmiGetBool(item, "IsClustered"); ok && isClustered {
					res.dynamicOrPool[num] = "Clustered disk (MSFT_Disk.IsClustered)"
				}
				if busVal, ok := wmiGetUint16(item, "BusType"); ok {
					if reason, protected := classifyDynamicOrPoolBusType(busVal); protected {
						res.dynamicOrPool[num] = reason
					}
				}
				return nil
			}); err != nil {
			return err
		}

		if err := execWMIQuery(ctx, storageSvc,
			"SELECT DeviceId, CannotPoolReason FROM MSFT_PhysicalDisk",
			func(item *ole.IDispatch) error {
				devID, ok := wmiGetString(item, "DeviceId")
				if !ok {
					return nil
				}
				num64, parseErr := strconv.ParseUint(strings.TrimSpace(devID), 10, 32)
				if parseErr != nil {
					return nil
				}
				dn := uint32(num64)
				for _, reasonCode := range wmiGetUint16Array(item, "CannotPoolReason") {
					switch reasonCode {
					case cannotPoolInAPool:
						res.dynamicOrPool[dn] = "Storage Spaces pool member disk (CannotPoolReason=InAPool)"
					case cannotPoolInUseByCluster:
						res.dynamicOrPool[dn] = "Clustered physical disk (CannotPoolReason=InUseByCluster)"
					}
				}
				return nil
			}); err != nil {
			return err
		}

		if err := execWMIQuery(ctx, storageSvc,
			"SELECT DiskNumber, Guid, Offset, GptType, MbrType, AccessPaths, IsSystem, IsBoot FROM MSFT_Partition",
			func(item *ole.IDispatch) error {
				dn, ok := wmiGetUint32(item, "DiskNumber")
				if !ok {
					return nil
				}
				// Read AccessPaths via ToValueArray (never ToStringArray on WMI SAFEARRAY).
				_ = wmiGetStringArray(item, "AccessPaths")

				if guid, ok := wmiGetString(item, "Guid"); ok {
					if norm := normalizeGUID(guid); norm != "" && norm != "00000000-0000-0000-0000-000000000000" {
						res.partGUIDToDisk[norm] = append(res.partGUIDToDisk[norm], dn)
					}
				}
				if off, ok := wmiGetUint64(item, "Offset"); ok {
					if res.partOffsets[dn] == nil {
						res.partOffsets[dn] = make(map[uint64]struct{})
					}
					res.partOffsets[dn][off] = struct{}{}
				}

				if isSys, ok := wmiGetBool(item, "IsSystem"); ok && isSys {
					if _, exists := res.activeBoot[dn]; !exists {
						res.activeBoot[dn] = "Active system partition (MSFT_Partition.IsSystem)"
					}
				}
				if isBoot, ok := wmiGetBool(item, "IsBoot"); ok && isBoot {
					if _, exists := res.activeOS[dn]; !exists {
						res.activeOS[dn] = "Active boot partition (MSFT_Partition.IsBoot)"
					}
				}

				gptType, _ := wmiGetString(item, "GptType")
				upperGPT := strings.ToUpper(strings.TrimSpace(gptType))
				mbrType, _ := wmiGetUint16(item, "MbrType")

				switch upperGPT {
				case gptTypeLDMMetadata, gptTypeLDMData:
					res.dynamicOrPool[dn] = "Dynamic disk (GPT LDM partition)"
				case gptTypeEFI:
					res.candidateForeign[dn] = appendUniqueStrings(res.candidateForeign[dn], "EFI System Partition")
				case gptTypeRecovery:
					res.candidateForeign[dn] = appendUniqueStrings(res.candidateForeign[dn], "Recovery")
				}
				if mbrType == mbrTypeLDM {
					res.dynamicOrPool[dn] = "Dynamic disk (MBR LDM type 0x42)"
				} else if mbrType == mbrTypeRecovery {
					res.candidateForeign[dn] = appendUniqueStrings(res.candidateForeign[dn], "Recovery")
				}
				return nil
			}); err != nil {
			return err
		}

		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

func classifyDynamicOrPoolBusType(busVal uint16) (string, bool) {
	switch busVal {
	case busTypeRAID:
		return "RAID array whose underlying physical members cannot be safely resolved", true
	case busTypeStorageSpaces:
		return "Storage Spaces virtual disk (BusType=16)", true
	case busTypeVirtual, busTypeFileBackedVirtual:
		return fmt.Sprintf("Windows virtual disk (BusType=%d)", busVal), true
	default:
		return "", false
	}
}

func classifyCOMInitCode(code uintptr) (uninit bool, ok bool) {
	switch uint32(code) {
	case uint32(hrSFalse):
		return true, true
	case uint32(hrRPCChangedMode):
		return false, true
	default:
		return false, false
	}
}

func withCOM(fn func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED)
	if err != nil {
		var oleErr *ole.OleError
		if errors.As(err, &oleErr) {
			uninit, ok := classifyCOMInitCode(oleErr.Code())
			if !ok {
				return fmt.Errorf("CoInitializeEx: %w", err)
			}
			if uninit {
				defer ole.CoUninitialize()
			}
		} else {
			return fmt.Errorf("CoInitializeEx: %w", err)
		}
	} else {
		defer ole.CoUninitialize()
	}

	return fn()
}

func connectWMIService(locator *ole.IDispatch, namespace string) (*ole.IDispatch, error) {
	serviceVar, err := oleutil.CallMethod(locator, "ConnectServer", nil, namespace)
	if err != nil {
		return nil, fmt.Errorf("ConnectServer(%s): %w", namespace, err)
	}
	defer serviceVar.Clear()

	svc := serviceVar.ToIDispatch()
	if svc == nil {
		return nil, fmt.Errorf("ConnectServer(%s): nil IDispatch", namespace)
	}
	svc.AddRef()
	return svc, nil
}

func execWMIQuery(ctx context.Context, svc *ole.IDispatch, wql string, fn func(item *ole.IDispatch) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	resultVar, err := oleutil.CallMethod(svc, "ExecQuery", wql)
	if err != nil {
		return fmt.Errorf("ExecQuery(%q): %w", wql, err)
	}
	defer resultVar.Clear()

	resultSet := resultVar.ToIDispatch()
	if resultSet == nil {
		return fmt.Errorf("ExecQuery(%q): nil result set", wql)
	}

	newEnumVar, err := oleutil.GetProperty(resultSet, "_NewEnum")
	if err != nil {
		return fmt.Errorf("_NewEnum: %w", err)
	}
	defer newEnumVar.Clear()

	unk := newEnumVar.ToIUnknown()
	if unk == nil {
		return errors.New("_NewEnum: nil IUnknown")
	}
	enum, err := unk.IEnumVARIANT(ole.IID_IEnumVariant)
	if err != nil {
		return fmt.Errorf("IEnumVARIANT: %w", err)
	}
	defer enum.Release()

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		itemVar, length, nextErr := enum.Next(1)
		if length == 0 {
			if nextErr != nil {
				var oleErr *ole.OleError
				if !errors.As(nextErr, &oleErr) || uint32(oleErr.Code()) != uint32(hrSFalse) {
					return fmt.Errorf("enum.Next: %w", nextErr)
				}
			}
			break
		}
		if nextErr != nil {
			_ = itemVar.Clear()
			return fmt.Errorf("enum.Next: %w", nextErr)
		}

		err := func() error {
			defer itemVar.Clear()
			item := itemVar.ToIDispatch()
			if item == nil {
				return nil
			}
			return fn(item)
		}()
		if err != nil {
			return err
		}
	}
	return nil
}

func wmiGetString(item *ole.IDispatch, prop string) (string, bool) {
	v, err := oleutil.GetProperty(item, prop)
	if err != nil || v == nil {
		return "", false
	}
	defer v.Clear()
	if v.VT == ole.VT_NULL || v.VT == ole.VT_EMPTY {
		return "", false
	}
	if v.VT == ole.VT_BSTR {
		return strings.TrimSpace(v.ToString()), true
	}
	val := v.Value()
	if val == nil {
		return "", false
	}
	return strings.TrimSpace(fmt.Sprint(val)), true
}

func wmiGetStringArray(item *ole.IDispatch, prop string) []string {
	v, err := oleutil.GetProperty(item, prop)
	if err != nil || v == nil {
		return nil
	}
	defer v.Clear()
	if v.VT == ole.VT_NULL || v.VT == ole.VT_EMPTY {
		return nil
	}
	arr := v.ToArray()
	if arr == nil || arr.Array == nil {
		return nil
	}
	return stringsFromVariantValues(arr.ToValueArray())
}

func stringsFromVariantValues(values []any) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, raw := range values {
		if s, ok := raw.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func wmiGetUint16Array(item *ole.IDispatch, prop string) []uint16 {
	v, err := oleutil.GetProperty(item, prop)
	if err != nil || v == nil {
		return nil
	}
	defer v.Clear()
	if v.VT == ole.VT_NULL || v.VT == ole.VT_EMPTY {
		return nil
	}
	arr := v.ToArray()
	if arr == nil || arr.Array == nil {
		return nil
	}
	return uint16sFromVariantValues(arr.ToValueArray())
}

func uint16sFromVariantValues(values []any) []uint16 {
	if len(values) == 0 {
		return nil
	}
	out := make([]uint16, 0, len(values))
	for _, raw := range values {
		if n, ok := anyToUint64(raw); ok && n <= math.MaxUint16 {
			out = append(out, uint16(n))
		}
	}
	return out
}

func wmiGetBool(item *ole.IDispatch, prop string) (bool, bool) {
	v, err := oleutil.GetProperty(item, prop)
	if err != nil || v == nil {
		return false, false
	}
	defer v.Clear()
	if v.VT == ole.VT_NULL || v.VT == ole.VT_EMPTY {
		return false, false
	}
	b, ok := v.Value().(bool)
	return b, ok
}

func wmiGetUint16(item *ole.IDispatch, prop string) (uint16, bool) {
	u, ok := wmiGetUint64(item, prop)
	if !ok || u > math.MaxUint16 {
		return 0, false
	}
	return uint16(u), true
}

func wmiGetUint32(item *ole.IDispatch, prop string) (uint32, bool) {
	u, ok := wmiGetUint64(item, prop)
	if !ok || u > math.MaxUint32 {
		return 0, false
	}
	return uint32(u), true
}

func wmiGetUint64(item *ole.IDispatch, prop string) (uint64, bool) {
	v, err := oleutil.GetProperty(item, prop)
	if err != nil || v == nil {
		return 0, false
	}
	defer v.Clear()
	if v.VT == ole.VT_NULL || v.VT == ole.VT_EMPTY {
		return 0, false
	}
	return anyToUint64(v.Value())
}

func anyToUint64(raw any) (uint64, bool) {
	switch val := raw.(type) {
	case uint64:
		return val, true
	case int64:
		if val < 0 {
			return 0, false
		}
		return uint64(val), true
	case uint32:
		return uint64(val), true
	case int32:
		if val < 0 {
			return 0, false
		}
		return uint64(val), true
	case uint16:
		return uint64(val), true
	case int16:
		if val < 0 {
			return 0, false
		}
		return uint64(val), true
	case uint8:
		return uint64(val), true
	case int8:
		if val < 0 {
			return 0, false
		}
		return uint64(val), true
	case uint:
		return uint64(val), true
	case int:
		if val < 0 {
			return 0, false
		}
		return uint64(val), true
	case string:
		u, parseErr := strconv.ParseUint(strings.TrimSpace(val), 10, 64)
		if parseErr != nil {
			return 0, false
		}
		return u, true
	default:
		return 0, false
	}
}

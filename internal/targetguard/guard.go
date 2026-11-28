// Package targetguard performs pre-flight safety verification, volume lock
// orchestration, and independent operation-layer target authorization before
// any destructive disk handle is opened.
package targetguard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"cleanslate/internal/discovery"
	"cleanslate/internal/systemguard"
	"cleanslate/internal/volumecontrol"
)

const (
	checkNameReEnumerated      = "Drives re-enumerated"
	checkNameIdentityMatch     = "Target identity matches selection"
	checkNameHandleMatch       = "Opened device handle matches target"
	checkNameNoProtectedVolume = "No protected or unresolved volume on target"
	checkNameVolumesLocked     = "Target volumes locked and dismounted"
)

// CheckItem represents one numbered pre-flight safety check on Screen 1f.
type CheckItem struct {
	Name   string
	Detail string
	Passed bool
	Error  string
}

// PreFlightResult captures the outcome of all 5 pre-flight checks along with
// the re-resolved target DriveInfo and live VolumeLease when Passed is true.
type PreFlightResult struct {
	Passed        bool
	Checks        []CheckItem
	ResolvedDrive discovery.DriveInfo
	Lease         *volumecontrol.VolumeLease
}

// Confirmation captures the operator's explicit final confirmation payload
// verified independently by AuthorizeAndOpen.
type Confirmation struct {
	Model            string
	CapacityBytes    uint64
	SerialOrUniqueID string
	Confirmed        bool
}

// AuthorizedTarget holds the verified physical drive metadata, active volume
// lease, opened destructive raw handle, and an idempotent Cleanup helper.
type AuthorizedTarget struct {
	Drive     discovery.DriveInfo
	Lease     *volumecontrol.VolumeLease
	RawHandle io.Closer
	Cleanup   func() error
}

// HandleOpener opens a destructive raw physical drive handle and verifies its
// hardware identity before returning the handle.
type HandleOpener interface {
	OpenAndVerify(ctx context.Context, devicePath string, expected discovery.StableIdentity) (io.Closer, error)
}

// Authorizer enforces fail-closed pre-flight checks and operation-layer target
// authorization before opening destructive disk handles.
type Authorizer struct {
	prober discovery.DiskProber
	topo   systemguard.TopologySource
	vols   *volumecontrol.Manager
	opener HandleOpener
}

// NewAuthorizer constructs an Authorizer from its storage and guard dependencies.
func NewAuthorizer(
	prober discovery.DiskProber,
	topo systemguard.TopologySource,
	vols *volumecontrol.Manager,
	opener HandleOpener,
) *Authorizer {
	return &Authorizer{
		prober: prober,
		topo:   topo,
		vols:   vols,
		opener: opener,
	}
}

// RunPreFlight runs the 5 pre-flight checks for Screen 1f without opening a
// destructive handle. If any earlier check fails, volumes are NOT locked and
// Lease is nil. If volume locking fails, Passed is false and Lease is nil.
func (a *Authorizer) RunPreFlight(ctx context.Context, selected discovery.DriveInfo) (*PreFlightResult, error) {
	if a == nil || a.prober == nil || a.topo == nil || a.vols == nil {
		return nil, errors.New("targetguard authorizer is missing required dependencies")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	checks := []CheckItem{
		{Name: checkNameReEnumerated},
		{Name: checkNameIdentityMatch},
		{Name: checkNameHandleMatch},
		{Name: checkNameNoProtectedVolume},
		{Name: checkNameVolumesLocked},
	}

	failAt := func(idx int, err error, resolved discovery.DriveInfo) *PreFlightResult {
		checks[idx].Passed = false
		checks[idx].Error = err.Error()
		for j := idx + 1; j < len(checks); j++ {
			checks[j].Passed = false
			checks[j].Error = "skipped: previous safety check failed"
		}
		return &PreFlightResult{
			Passed:        false,
			Checks:        checks,
			ResolvedDrive: resolved,
			Lease:         nil,
		}
	}

	// 1. Re-enumerate physical drives.
	drives, err := a.prober.Enumerate(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return failAt(0, fmt.Errorf("re-enumerate physical drives: %w", err), discovery.DriveInfo{}), nil
	}
	checks[0].Passed = true
	checks[0].Detail = fmt.Sprintf("Enumerated %d physical drive(s)", len(drives))

	// 2. Match selected target by StableIdentity (not DiskNumber alone).
	resolved, err := findMatchingDrive(drives, selected)
	if err != nil {
		return failAt(1, err, discovery.DriveInfo{}), nil
	}
	checks[1].Passed = true
	checks[1].Detail = fmt.Sprintf("Matched Disk %d (%s, %s)", resolved.DiskNumber, resolved.Identity.Model, resolved.Identity.DisplaySerial())

	// 3. Probe device path read-only and verify hardware identity.
	probe, err := a.prober.ProbeDevicePath(ctx, resolved.DevicePath)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return failAt(2, fmt.Errorf("probe device handle %s: %w", resolved.DevicePath, err), resolved), nil
	}
	if err := verifyRawProbeIdentity(probe, selected.Identity, resolved.DevicePath); err != nil {
		return failAt(2, err, resolved), nil
	}
	checks[2].Passed = true
	checks[2].Detail = fmt.Sprintf("Verified read-only handle on %s", resolved.DevicePath)

	// 4. Re-evaluate active host topology and drive protection fail-closed.
	evaluated, _, err := a.evaluateTargetProtection(ctx, drives, selected)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if evaluated.Identity.CapacityBytes == 0 && strings.TrimSpace(evaluated.DevicePath) == "" {
			evaluated = resolved
		}
		return failAt(3, err, evaluated), nil
	}
	resolved = evaluated
	checks[3].Passed = true
	checks[3].Detail = fmt.Sprintf("No protected or unresolved volumes (%s)", resolved.StatusLabel)

	// 5. Lock and dismount all volumes on the target disk.
	lease, err := a.vols.LockAndDismount(resolved.DiskNumber)
	if err != nil {
		return failAt(4, err, resolved), nil
	}
	checks[4].Passed = true
	if len(lease.LockedVolumes) == 0 {
		checks[4].Detail = fmt.Sprintf("Disk %d has 0 volumes (raw/unpartitioned)", resolved.DiskNumber)
	} else {
		checks[4].Detail = fmt.Sprintf("Locked and dismounted %d volume(s) on Disk %d", len(lease.LockedVolumes), resolved.DiskNumber)
	}

	return &PreFlightResult{
		Passed:        true,
		Checks:        checks,
		ResolvedDrive: resolved,
		Lease:         lease,
	}, nil
}

// AuthorizeAndOpen independently validates confirmation, re-enumerates and
// matches by StableIdentity, re-evaluates systemguard protection, secures a
// matching VolumeLease (releasing any stale lease on a relocated disk index),
// and opens the destructive raw disk handle via HandleOpener.OpenAndVerify.
func (a *Authorizer) AuthorizeAndOpen(
	ctx context.Context,
	selected discovery.DriveInfo,
	confirm Confirmation,
	existingLease *volumecontrol.VolumeLease,
) (*AuthorizedTarget, error) {
	if a == nil || a.prober == nil || a.topo == nil || a.vols == nil || a.opener == nil {
		return nil, errors.New("targetguard authorizer is missing required dependencies")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 1. Validate explicit confirmation before touching disks or leases.
	if err := validateConfirmation(selected, confirm); err != nil {
		return nil, err
	}

	releaseAndFail := func(cause error) (*AuthorizedTarget, error) {
		if relErr := existingLease.Release(); relErr != nil {
			return nil, errors.Join(cause, fmt.Errorf("release volume lease: %w", relErr))
		}
		return nil, cause
	}

	// 2. Re-enumerate drives and match by StableIdentity.
	drives, err := a.prober.Enumerate(ctx)
	if err != nil {
		return releaseAndFail(fmt.Errorf("re-enumerate drives: %w", err))
	}
	resolved, err := findMatchingDrive(drives, selected)
	if err != nil {
		return releaseAndFail(err)
	}

	// 3. Re-evaluate systemguard protection fail-closed.
	evaluated, topoSnap, err := a.evaluateTargetProtection(ctx, drives, selected)
	if err != nil {
		return releaseAndFail(err)
	}
	resolved = evaluated

	// 4. Ensure an active VolumeLease covering all current volumes on resolved.DiskNumber.
	var lease *volumecontrol.VolumeLease
	if existingLease != nil && !existingLease.IsReleased() {
		if existingLease.DiskNumber == resolved.DiskNumber && leaseCoversTargetVolumes(existingLease, resolved.DiskNumber, topoSnap.VolumeExtents) {
			lease = existingLease
		} else {
			if relErr := existingLease.Release(); relErr != nil {
				return nil, fmt.Errorf("release stale volume lease for disk %d: %w", existingLease.DiskNumber, relErr)
			}
		}
	}
	if lease == nil {
		lease, err = a.vols.LockAndDismount(resolved.DiskNumber)
		if err != nil {
			return nil, fmt.Errorf("lock and dismount volumes on disk %d: %w", resolved.DiskNumber, err)
		}
	}

	// 5. Open and verify the destructive handle; roll back lease on any failure.
	rawHandle, err := a.opener.OpenAndVerify(ctx, resolved.DevicePath, resolved.Identity)
	if err != nil || rawHandle == nil {
		if rawHandle != nil {
			_ = rawHandle.Close()
		}
		if err == nil {
			err = errors.New("handle opener returned nil handle")
		}
		if relErr := lease.Release(); relErr != nil {
			return nil, errors.Join(fmt.Errorf("open and verify %s: %w", resolved.DevicePath, err), fmt.Errorf("release volume lease: %w", relErr))
		}
		return nil, fmt.Errorf("open and verify %s: %w", resolved.DevicePath, err)
	}

	var cleanupOnce sync.Once
	var cleanupErr error
	cleanup := func() error {
		cleanupOnce.Do(func() {
			var errs []error
			if err := rawHandle.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close raw handle: %w", err))
			}
			if err := lease.Release(); err != nil {
				errs = append(errs, fmt.Errorf("release volume lease: %w", err))
			}
			cleanupErr = errors.Join(errs...)
		})
		return cleanupErr
	}

	return &AuthorizedTarget{
		Drive:     resolved,
		Lease:     lease,
		RawHandle: rawHandle,
		Cleanup:   cleanup,
	}, nil
}

func (a *Authorizer) evaluateTargetProtection(
	ctx context.Context,
	drives []discovery.DriveInfo,
	selected discovery.DriveInfo,
) (discovery.DriveInfo, systemguard.TopologySnapshot, error) {
	topoSnap, err := a.topo.Snapshot(ctx)
	if err != nil {
		return discovery.DriveInfo{}, systemguard.TopologySnapshot{}, fmt.Errorf("snapshot host topology: %w", err)
	}

	guardRes := systemguard.Evaluate(drives, topoSnap)
	if guardRes.GlobalBlockReason != "" {
		if matched, matchErr := findMatchingDrive(guardRes.Drives, selected); matchErr == nil {
			return matched, topoSnap, errors.New(guardRes.GlobalBlockReason)
		}
		return discovery.DriveInfo{}, topoSnap, errors.New(guardRes.GlobalBlockReason)
	}

	evaluated, err := findMatchingDrive(guardRes.Drives, selected)
	if err != nil {
		return discovery.DriveInfo{}, systemguard.TopologySnapshot{}, err
	}

	if evaluated.Eligibility != discovery.EligibleOverwrite && evaluated.Eligibility != discovery.EligibleNativeSanitize {
		detail := strings.Join(evaluated.BlockReasons, "; ")
		if detail == "" {
			detail = evaluated.StatusLabel
		}
		if detail == "" {
			detail = string(evaluated.Eligibility)
		}
		return evaluated, topoSnap, fmt.Errorf("target drive %d is not eligible (%s): %s", evaluated.DiskNumber, evaluated.Eligibility, detail)
	}

	return evaluated, topoSnap, nil
}

func leaseCoversTargetVolumes(lease *volumecontrol.VolumeLease, diskNumber uint32, extents []systemguard.VolumeExtent) bool {
	if lease == nil || lease.IsReleased() || lease.DiskNumber != diskNumber {
		return false
	}

	expected := make(map[string]struct{})
	for _, ext := range extents {
		if ext.BenignNonDisk || !extentTouchesDisk(ext.DiskNumbers, diskNumber) {
			continue
		}
		norm := normalizeVolumeGUID(ext.VolumeGUID)
		if norm == "" {
			return false
		}
		expected[norm] = struct{}{}
	}

	locked := make(map[string]struct{}, len(lease.LockedVolumes))
	for _, guid := range lease.LockedVolumes {
		norm := normalizeVolumeGUID(guid)
		if norm == "" {
			return false
		}
		locked[norm] = struct{}{}
	}

	if len(expected) != len(locked) {
		return false
	}
	for guid := range expected {
		if _, ok := locked[guid]; !ok {
			return false
		}
	}
	return true
}

func extentTouchesDisk(disks []uint32, target uint32) bool {
	for _, dn := range disks {
		if dn == target {
			return true
		}
	}
	return false
}

func normalizeVolumeGUID(guid string) string {
	return strings.ToUpper(strings.TrimRight(strings.TrimSpace(guid), `\`))
}

func validateConfirmation(selected discovery.DriveInfo, confirm Confirmation) error {
	if !confirm.Confirmed {
		return errors.New("explicit wipe confirmation checkbox is not confirmed")
	}
	if strings.TrimSpace(selected.Identity.Model) == "" {
		return errors.New("selected drive model is empty")
	}
	if confirm.Model != selected.Identity.Model {
		return fmt.Errorf("confirmation model %q does not match selected drive model %q", confirm.Model, selected.Identity.Model)
	}
	if selected.Identity.CapacityBytes == 0 || confirm.CapacityBytes != selected.Identity.CapacityBytes {
		return fmt.Errorf("confirmation capacity %d does not match selected drive capacity %d", confirm.CapacityBytes, selected.Identity.CapacityBytes)
	}
	expectedSerial := selected.Identity.DisplaySerial()
	if expectedSerial == "" {
		return errors.New("selected drive has no serial number or unique ID")
	}
	if confirm.SerialOrUniqueID != expectedSerial {
		return fmt.Errorf("confirmation serial/unique ID %q does not match selected drive %q", confirm.SerialOrUniqueID, expectedSerial)
	}
	return nil
}

func findMatchingDrive(drives []discovery.DriveInfo, selected discovery.DriveInfo) (discovery.DriveInfo, error) {
	if selected.Identity.DisplaySerial() == "" || selected.Identity.CapacityBytes == 0 {
		return discovery.DriveInfo{}, errors.New("selected target drive lacks stable hardware identity")
	}

	var matches []discovery.DriveInfo
	var occupant *discovery.DriveInfo
	for i := range drives {
		d := drives[i]
		if d.DiskNumber == selected.DiskNumber {
			copyDrive := d
			occupant = &copyDrive
		}
		if d.Identity.Matches(selected.Identity) {
			matches = append(matches, d)
		}
	}

	if len(matches) == 0 {
		if occupant != nil {
			return discovery.DriveInfo{}, fmt.Errorf(
				"target drive identity (%s, %s) not found; %s now holds %q (serial %q, %d bytes)",
				selected.Identity.Model,
				selected.Identity.DisplaySerial(),
				canonicalDevicePath(*occupant),
				occupant.Identity.Model,
				occupant.Identity.DisplaySerial(),
				occupant.Identity.CapacityBytes,
			)
		}
		return discovery.DriveInfo{}, fmt.Errorf(
			"target drive %q (%s) was not found during re-enumeration",
			selected.Identity.Model,
			selected.Identity.DisplaySerial(),
		)
	}
	if len(matches) > 1 {
		return discovery.DriveInfo{}, fmt.Errorf(
			"ambiguous target identity: %d drives matched %q (%s)",
			len(matches),
			selected.Identity.Model,
			selected.Identity.DisplaySerial(),
		)
	}

	matched := matches[0]
	matched.DevicePath = canonicalDevicePath(matched)
	return matched, nil
}

func canonicalDevicePath(d discovery.DriveInfo) string {
	if trimmed := strings.TrimSpace(d.DevicePath); trimmed != "" {
		return trimmed
	}
	return fmt.Sprintf(`\\.\PHYSICALDRIVE%d`, d.DiskNumber)
}

func verifyRawProbeIdentity(probe discovery.RawDiskProbe, expected discovery.StableIdentity, devicePath string) error {
	if probe.IsReadOnly {
		return fmt.Errorf("device %s is marked read-only", devicePath)
	}
	if probe.IsOffline {
		return fmt.Errorf("device %s is offline", devicePath)
	}
	if trimmedPath := strings.TrimSpace(probe.DevicePath); trimmedPath != "" && !strings.EqualFold(trimmedPath, strings.TrimSpace(devicePath)) {
		return fmt.Errorf("probe device path %q does not match expected %q", trimmedPath, devicePath)
	}

	if probe.IOCTLCapacityBytes > 0 && probe.WMICapacityBytes > 0 && probe.IOCTLCapacityBytes != probe.WMICapacityBytes {
		return fmt.Errorf("capacity conflict on %s (IOCTL=%d, WMI=%d)", devicePath, probe.IOCTLCapacityBytes, probe.WMICapacityBytes)
	}
	probeCap := probe.IOCTLCapacityBytes
	if probeCap == 0 {
		probeCap = probe.WMICapacityBytes
	}
	if probeCap == 0 || probeCap != expected.CapacityBytes {
		return fmt.Errorf("device %s capacity %d does not match expected %d", devicePath, probeCap, expected.CapacityBytes)
	}

	ioctlSer := strings.TrimSpace(probe.IOCTLSerial)
	wmiSer := strings.TrimSpace(probe.WMISerial)
	if ioctlSer != "" && wmiSer != "" && !strings.EqualFold(ioctlSer, wmiSer) {
		return fmt.Errorf("serial conflict on %s (IOCTL=%q, WMI=%q)", devicePath, ioctlSer, wmiSer)
	}
	probeSer := ioctlSer
	if probeSer == "" {
		probeSer = wmiSer
	}
	probeUID := strings.TrimSpace(probe.UniqueID)
	probeUIDs := make([]string, 0, 1+len(probe.UniqueIDs))
	if probeUID != "" {
		probeUIDs = append(probeUIDs, probeUID)
	}
	for _, uid := range probe.UniqueIDs {
		if trimmed := strings.TrimSpace(uid); trimmed != "" {
			probeUIDs = append(probeUIDs, trimmed)
		}
	}
	expSer := strings.TrimSpace(expected.Serial)
	expUID := strings.TrimSpace(expected.UniqueID)

	if probeSer == "" && len(probeUIDs) == 0 {
		return fmt.Errorf("opened device handle %s reported neither serial nor unique ID", devicePath)
	}
	if expSer != "" {
		if probeSer != "" {
			// On Windows 11, MSFT_Disk.UniqueId for USB/SATA drives is often a synthetic
			// string (such as USBSTOR\...) rather than a VPD Page 0x83 token, so a
			// matching hardware serial is authoritative when both serials are present.
			if !strings.EqualFold(probeSer, expSer) {
				return fmt.Errorf("device %s serial %q does not match expected %q", devicePath, probeSer, expSer)
			}
		} else if expUID == "" || !discovery.MatchesAnyUniqueID(expUID, probeUIDs) {
			return fmt.Errorf("device %s did not report expected serial %q", devicePath, expSer)
		}
	} else {
		if probeSer != "" {
			return fmt.Errorf("device %s reported unexpected serial %q", devicePath, probeSer)
		}
		if expUID == "" || !discovery.MatchesAnyUniqueID(expUID, probeUIDs) {
			return fmt.Errorf("device %s unique ID %q does not match expected %q", devicePath, probeUID, expUID)
		}
	}

	if probeModel := strings.TrimSpace(probe.Model); probeModel != "" && strings.TrimSpace(expected.Model) != "" {
		expModel := strings.TrimSpace(expected.Model)
		lowerProbe := strings.ToLower(probeModel)
		lowerExp := strings.ToLower(expModel)
		if lowerProbe != lowerExp && !strings.Contains(lowerProbe, lowerExp) && !strings.Contains(lowerExp, lowerProbe) {
			return fmt.Errorf("device %s model %q does not match expected %q", devicePath, probeModel, expected.Model)
		}
	}
	if probe.Bus != "" && probe.Bus != discovery.BusUnknown && expected.Bus != "" && expected.Bus != discovery.BusUnknown && probe.Bus != expected.Bus {
		return fmt.Errorf("device %s bus %q does not match expected %q", devicePath, probe.Bus, expected.Bus)
	}

	return nil
}

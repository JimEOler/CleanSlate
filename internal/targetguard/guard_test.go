package targetguard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	"cleanslate/internal/discovery"
	"cleanslate/internal/systemguard"
	"cleanslate/internal/volumecontrol"
)

type fakeDiskProber struct {
	drives     []discovery.DriveInfo
	enumErr    error
	probes     map[string]discovery.RawDiskProbe
	probeErrs  map[string]error
	probeCalls []string
}

func (p *fakeDiskProber) Enumerate(ctx context.Context) ([]discovery.DriveInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.enumErr != nil {
		return nil, p.enumErr
	}
	return p.drives, nil
}

func (p *fakeDiskProber) ProbeDevicePath(ctx context.Context, devicePath string) (discovery.RawDiskProbe, error) {
	if err := ctx.Err(); err != nil {
		return discovery.RawDiskProbe{}, err
	}
	p.probeCalls = append(p.probeCalls, devicePath)
	if err := p.probeErrs[devicePath]; err != nil {
		return discovery.RawDiskProbe{}, err
	}
	probe, ok := p.probes[devicePath]
	if !ok {
		return discovery.RawDiskProbe{}, fmt.Errorf("no probe registered for %s", devicePath)
	}
	return probe, nil
}

type fakeTopologySource struct {
	snap systemguard.TopologySnapshot
	err  error
}

func (t *fakeTopologySource) Snapshot(ctx context.Context) (systemguard.TopologySnapshot, error) {
	if err := ctx.Err(); err != nil {
		return systemguard.TopologySnapshot{}, err
	}
	if t.err != nil {
		return systemguard.TopologySnapshot{}, t.err
	}
	return t.snap, nil
}

type fakeVolHandle struct {
	closeCalls int
	lockErr    error
}

func (h *fakeVolHandle) Lock() error     { return h.lockErr }
func (h *fakeVolHandle) Dismount() error { return nil }
func (h *fakeVolHandle) Close() error {
	h.closeCalls++
	return nil
}

type fakeVolumeAPI struct {
	extents   []systemguard.VolumeExtent
	listErr   error
	handles   map[string]*fakeVolHandle
	openCalls []string
}

func (a *fakeVolumeAPI) ListVolumeExtents() ([]systemguard.VolumeExtent, error) {
	if a.listErr != nil {
		return nil, a.listErr
	}
	return a.extents, nil
}

func (a *fakeVolumeAPI) OpenVolumeRW(guid string) (volumecontrol.VolumeHandle, error) {
	a.openCalls = append(a.openCalls, guid)
	h, ok := a.handles[guid]
	if !ok {
		return nil, fmt.Errorf("unexpected volume %s", guid)
	}
	return h, nil
}

type fakeCloser struct {
	closeCalls int
	closeErr   error
	onClose    func()
}

func (c *fakeCloser) Close() error {
	c.closeCalls++
	if c.onClose != nil {
		c.onClose()
	}
	return c.closeErr
}

type fakeHandleOpener struct {
	calls        []openCall
	returnHandle *fakeCloser
	err          error
}

type openCall struct {
	devicePath string
	expected   discovery.StableIdentity
}

func (o *fakeHandleOpener) OpenAndVerify(ctx context.Context, devicePath string, expected discovery.StableIdentity) (io.Closer, error) {
	o.calls = append(o.calls, openCall{devicePath: devicePath, expected: expected})
	if o.err != nil {
		return nil, o.err
	}
	if o.returnHandle == nil {
		o.returnHandle = &fakeCloser{}
	}
	return o.returnHandle, nil
}

func sampleDrive(diskNum uint32, model string, serial string, capBytes uint64) discovery.DriveInfo {
	return discovery.DriveInfo{
		DiskNumber: diskNum,
		DevicePath: fmt.Sprintf(`\\.\PHYSICALDRIVE%d`, diskNum),
		Identity: discovery.StableIdentity{
			Serial:        serial,
			Model:         model,
			CapacityBytes: capBytes,
			Bus:           discovery.BusSATA,
			Media:         discovery.MediaHDD,
		},
		LogicalSectorBytes:  512,
		PhysicalSectorBytes: 4096,
		Eligibility:         discovery.EligibleOverwrite,
		StatusLabel:         "Eligible · overwrite",
	}
}

func probeFromDrive(d discovery.DriveInfo) discovery.RawDiskProbe {
	return discovery.RawDiskProbe{
		DiskNumber:          d.DiskNumber,
		DevicePath:          d.DevicePath,
		Model:               d.Identity.Model,
		IOCTLSerial:         d.Identity.Serial,
		UniqueID:            d.Identity.UniqueID,
		IOCTLCapacityBytes:  d.Identity.CapacityBytes,
		LogicalSectorBytes:  d.LogicalSectorBytes,
		PhysicalSectorBytes: d.PhysicalSectorBytes,
		Bus:                 d.Identity.Bus,
	}
}

func TestRunPreFlight_AllFiveChecksPassAndReturnLease(t *testing.T) {
	hostOS := sampleDrive(0, "Samsung SSD 990 PRO", "OS-0000", 1000204886016)
	target := sampleDrive(1, "WDC WD2003FZEX", "WD-TARGET-1111", 2000398934016)
	volGUID := `\\?\Volume{11111111-1111-1111-1111-111111111111}\`

	prober := &fakeDiskProber{
		drives: []discovery.DriveInfo{hostOS, target},
		probes: map[string]discovery.RawDiskProbe{
			target.DevicePath: probeFromDrive(target),
		},
	}
	topo := &fakeTopologySource{
		snap: systemguard.TopologySnapshot{
			VolumeExtents: []systemguard.VolumeExtent{
				{VolumeGUID: `\\?\Volume{0000}\`, MountPoint: `C:\`, DiskNumbers: []uint32{0}},
				{VolumeGUID: volGUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
			},
			ActiveOSDisks: map[uint32]string{0: `C:\`},
		},
	}
	volHandle := &fakeVolHandle{}
	volAPI := &fakeVolumeAPI{
		extents: topo.snap.VolumeExtents,
		handles: map[string]*fakeVolHandle{volGUID: volHandle},
	}
	opener := &fakeHandleOpener{}

	auth := NewAuthorizer(prober, topo, volumecontrol.NewManager(volAPI), opener)
	res, err := auth.RunPreFlight(context.Background(), target)
	if err != nil {
		t.Fatalf("RunPreFlight unexpected error: %v", err)
	}
	if res == nil {
		t.Fatalf("RunPreFlight returned nil result")
	}
	if !res.Passed {
		t.Fatalf("RunPreFlight Passed = false, want true; checks = %+v", res.Checks)
	}

	wantNames := []string{
		"Drives re-enumerated",
		"Target identity matches selection",
		"Opened device handle matches target",
		"No protected or unresolved volume on target",
		"Target volumes locked and dismounted",
	}
	if len(res.Checks) != len(wantNames) {
		t.Fatalf("len(Checks) = %d, want %d", len(res.Checks), len(wantNames))
	}
	for i, wantName := range wantNames {
		if res.Checks[i].Name != wantName {
			t.Fatalf("Checks[%d].Name = %q, want %q", i, res.Checks[i].Name, wantName)
		}
		if !res.Checks[i].Passed {
			t.Fatalf("Checks[%d] (%s) Passed = false, Error = %q", i, wantName, res.Checks[i].Error)
		}
	}

	if res.ResolvedDrive.DiskNumber != 1 {
		t.Fatalf("ResolvedDrive.DiskNumber = %d, want 1", res.ResolvedDrive.DiskNumber)
	}
	if res.Lease == nil {
		t.Fatalf("RunPreFlight Lease = nil, want live VolumeLease")
	}
	if !reflect.DeepEqual(res.Lease.LockedVolumes, []string{volGUID}) {
		t.Fatalf("Lease.LockedVolumes = %v, want [%s]", res.Lease.LockedVolumes, volGUID)
	}
	if volHandle.closeCalls != 0 {
		t.Fatalf("volHandle closed prematurely before Release(): closeCalls=%d", volHandle.closeCalls)
	}
	if len(opener.calls) != 0 {
		t.Fatalf("RunPreFlight must NOT call destructive HandleOpener, got %v", opener.calls)
	}
	if err := res.Lease.Release(); err != nil {
		t.Fatalf("Lease.Release() error: %v", err)
	}
	if volHandle.closeCalls != 1 {
		t.Fatalf("volHandle closeCalls after Release = %d, want 1", volHandle.closeCalls)
	}

	t.Run("does_not_lock_if_earlier_check_fails_and_returns_nil_lease_on_lock_failure", func(t *testing.T) {
		badProbe := probeFromDrive(target)
		badProbe.IOCTLSerial = "DIFFERENT-SERIAL"
		proberBadHandle := &fakeDiskProber{
			drives: []discovery.DriveInfo{hostOS, target},
			probes: map[string]discovery.RawDiskProbe{
				target.DevicePath: badProbe,
			},
		}
		volAPISpy := &fakeVolumeAPI{
			extents: topo.snap.VolumeExtents,
			handles: map[string]*fakeVolHandle{volGUID: {}},
		}
		resFail3, errFail3 := NewAuthorizer(proberBadHandle, topo, volumecontrol.NewManager(volAPISpy), opener).
			RunPreFlight(context.Background(), target)
		if errFail3 != nil {
			t.Fatalf("unexpected error on check 3 failure: %v", errFail3)
		}
		if resFail3.Passed || resFail3.Lease != nil {
			t.Fatalf("expected Passed=false and Lease=nil, got Passed=%v Lease=%+v", resFail3.Passed, resFail3.Lease)
		}
		if resFail3.Checks[2].Passed {
			t.Fatalf("Checks[2] should fail on handle serial mismatch")
		}
		if len(volAPISpy.openCalls) != 0 {
			t.Fatalf("LockAndDismount must NOT run when Check 3 fails, openCalls=%v", volAPISpy.openCalls)
		}

		// Now test Check 5 failure returns Passed=false and Lease=nil.
		volAPILockFail := &fakeVolumeAPI{
			extents: topo.snap.VolumeExtents,
			handles: map[string]*fakeVolHandle{volGUID: {lockErr: errors.New("lock denied")}},
		}
		resFail5, errFail5 := NewAuthorizer(prober, topo, volumecontrol.NewManager(volAPILockFail), opener).
			RunPreFlight(context.Background(), target)
		if errFail5 != nil {
			t.Fatalf("unexpected error on check 5 failure: %v", errFail5)
		}
		if resFail5.Passed || resFail5.Lease != nil {
			t.Fatalf("expected Passed=false and Lease=nil when lock fails, got Passed=%v Lease=%+v", resFail5.Passed, resFail5.Lease)
		}
		if resFail5.Checks[4].Passed || resFail5.Checks[4].Error == "" {
			t.Fatalf("Checks[4] should record failure details, got %+v", resFail5.Checks[4])
		}
	})
}

func TestAuthorizeAndOpen_RejectsStaleDiskIndexSwap(t *testing.T) {
	selected := sampleDrive(1, "WDC WD2003FZEX", "WD-ORIGINAL-1111", 2000398934016)
	swapped := sampleDrive(1, "Seagate Barracuda", "ST-IMPOSTOR-9999", 500107862016)

	prober := &fakeDiskProber{
		drives: []discovery.DriveInfo{swapped},
	}
	topo := &fakeTopologySource{
		snap: systemguard.TopologySnapshot{},
	}
	volAPI := &fakeVolumeAPI{}
	opener := &fakeHandleOpener{}

	auth := NewAuthorizer(prober, topo, volumecontrol.NewManager(volAPI), opener)
	confirm := Confirmation{
		Model:            selected.Identity.Model,
		CapacityBytes:    selected.Identity.CapacityBytes,
		SerialOrUniqueID: selected.Identity.DisplaySerial(),
		Confirmed:        true,
	}

	target, err := auth.AuthorizeAndOpen(context.Background(), selected, confirm, nil)
	if err == nil {
		t.Fatalf("AuthorizeAndOpen expected error on stale disk index swap, got nil")
	}
	if target != nil {
		t.Fatalf("AuthorizeAndOpen expected nil target on error, got %+v", target)
	}
	if len(opener.calls) != 0 {
		t.Fatalf("HandleOpener.OpenAndVerify MUST NOT be called on stale disk swap, got %v", opener.calls)
	}
	if len(volAPI.openCalls) != 0 {
		t.Fatalf("volumes MUST NOT be locked on stale disk swap, got %v", volAPI.openCalls)
	}
}

func TestAuthorizeAndOpen_FollowsRelocatedDiskIndexByStableIdentity(t *testing.T) {
	selected := sampleDrive(1, "WDC WD2003FZEX", "WD-TARGET-1111", 2000398934016)
	otherOnDisk1 := sampleDrive(1, "USB Flash", "OTHER-USB-9999", 32010928128)
	relocated := sampleDrive(2, "WDC WD2003FZEX", "WD-TARGET-1111", 2000398934016)

	oldVolGUID := `\\?\Volume{11111111-1111-1111-1111-111111111111}\`
	newVolGUID := `\\?\Volume{22222222-2222-2222-2222-222222222222}\`

	// Acquire an existing lease for Disk 1 from earlier pre-flight.
	staleVolHandle := &fakeVolHandle{}
	staleVolAPI := &fakeVolumeAPI{
		extents: []systemguard.VolumeExtent{
			{VolumeGUID: oldVolGUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
		},
		handles: map[string]*fakeVolHandle{oldVolGUID: staleVolHandle},
	}
	staleLease, err := volumecontrol.NewManager(staleVolAPI).LockAndDismount(1)
	if err != nil {
		t.Fatalf("setup stale lease error: %v", err)
	}

	// Re-enumeration now shows the target moved to Disk 2, while Disk 1 holds another disk.
	prober := &fakeDiskProber{
		drives: []discovery.DriveInfo{otherOnDisk1, relocated},
	}
	topo := &fakeTopologySource{
		snap: systemguard.TopologySnapshot{
			VolumeExtents: []systemguard.VolumeExtent{
				{VolumeGUID: newVolGUID, MountPoint: `F:\`, DiskNumbers: []uint32{2}},
			},
		},
	}
	newVolHandle := &fakeVolHandle{}
	volAPI := &fakeVolumeAPI{
		extents: topo.snap.VolumeExtents,
		handles: map[string]*fakeVolHandle{newVolGUID: newVolHandle},
	}
	var events []string
	rawCloser := &fakeCloser{
		onClose: func() { events = append(events, "rawClosed") },
	}
	opener := &fakeHandleOpener{returnHandle: rawCloser}

	auth := NewAuthorizer(prober, topo, volumecontrol.NewManager(volAPI), opener)
	confirm := Confirmation{
		Model:            selected.Identity.Model,
		CapacityBytes:    selected.Identity.CapacityBytes,
		SerialOrUniqueID: selected.Identity.DisplaySerial(),
		Confirmed:        true,
	}

	got, err := auth.AuthorizeAndOpen(context.Background(), selected, confirm, staleLease)
	if err != nil {
		t.Fatalf("AuthorizeAndOpen unexpected error on relocated target: %v", err)
	}
	if got == nil {
		t.Fatalf("AuthorizeAndOpen returned nil target")
	}

	// Stale Disk 1 lease MUST be released.
	if staleVolHandle.closeCalls != 1 {
		t.Fatalf("stale Disk 1 lease handle closeCalls = %d, want 1", staleVolHandle.closeCalls)
	}
	// Disk 2 volume MUST be locked.
	if got.Lease == nil || got.Lease.DiskNumber != 2 {
		t.Fatalf("got.Lease = %+v, want DiskNumber=2", got.Lease)
	}
	if !reflect.DeepEqual(got.Lease.LockedVolumes, []string{newVolGUID}) {
		t.Fatalf("got.Lease.LockedVolumes = %v, want [%s]", got.Lease.LockedVolumes, newVolGUID)
	}
	// Opener MUST open \\.\PHYSICALDRIVE2 with matched identity.
	if len(opener.calls) != 1 {
		t.Fatalf("opener calls = %d, want 1", len(opener.calls))
	}
	if opener.calls[0].devicePath != `\\.\PHYSICALDRIVE2` {
		t.Fatalf("opened devicePath = %q, want %q", opener.calls[0].devicePath, `\\.\PHYSICALDRIVE2`)
	}
	if !opener.calls[0].expected.Matches(selected.Identity) {
		t.Fatalf("opened expected identity %+v does not match %+v", opener.calls[0].expected, selected.Identity)
	}
	if got.Drive.DiskNumber != 2 || got.Drive.DevicePath != `\\.\PHYSICALDRIVE2` {
		t.Fatalf("got.Drive = %+v, want DiskNumber=2 / PHYSICALDRIVE2", got.Drive)
	}

	if err := got.Cleanup(); err != nil {
		t.Fatalf("Cleanup() error: %v", err)
	}
	if rawCloser.closeCalls != 1 {
		t.Fatalf("rawCloser closeCalls = %d, want 1", rawCloser.closeCalls)
	}
	if newVolHandle.closeCalls != 1 {
		t.Fatalf("newVolHandle closeCalls = %d, want 1", newVolHandle.closeCalls)
	}
	if len(events) == 0 || events[0] != "rawClosed" {
		t.Fatalf("expected raw handle closed during Cleanup, events=%v", events)
	}
}

func TestAuthorizeAndOpen_RejectsHandleIdentityMismatch(t *testing.T) {
	selected := sampleDrive(1, "WDC WD2003FZEX", "WD-TARGET-1111", 2000398934016)
	volGUID := `\\?\Volume{11111111-1111-1111-1111-111111111111}\`

	prober := &fakeDiskProber{
		drives: []discovery.DriveInfo{selected},
	}
	topo := &fakeTopologySource{
		snap: systemguard.TopologySnapshot{
			VolumeExtents: []systemguard.VolumeExtent{
				{VolumeGUID: volGUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
			},
		},
	}
	volHandle := &fakeVolHandle{}
	volAPI := &fakeVolumeAPI{
		extents: topo.snap.VolumeExtents,
		handles: map[string]*fakeVolHandle{volGUID: volHandle},
	}
	opener := &fakeHandleOpener{
		err: errors.New("opened handle identity mismatch"),
	}

	auth := NewAuthorizer(prober, topo, volumecontrol.NewManager(volAPI), opener)
	confirm := Confirmation{
		Model:            selected.Identity.Model,
		CapacityBytes:    selected.Identity.CapacityBytes,
		SerialOrUniqueID: selected.Identity.DisplaySerial(),
		Confirmed:        true,
	}

	target, err := auth.AuthorizeAndOpen(context.Background(), selected, confirm, nil)
	if err == nil {
		t.Fatalf("AuthorizeAndOpen expected error on OpenAndVerify mismatch, got nil")
	}
	if target != nil {
		t.Fatalf("AuthorizeAndOpen expected nil target on error, got %+v", target)
	}
	if !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("error = %v, want mismatch detail", err)
	}
	if volHandle.closeCalls != 1 {
		t.Fatalf("newly acquired volume lease MUST be released on OpenAndVerify failure, closeCalls=%d", volHandle.closeCalls)
	}
}

func TestAuthorizeAndOpen_RejectsBadConfirmationOrProtectedDisk(t *testing.T) {
	selected := sampleDrive(1, "WDC WD2003FZEX", "WD-TARGET-1111", 2000398934016)
	validConfirm := Confirmation{
		Model:            selected.Identity.Model,
		CapacityBytes:    selected.Identity.CapacityBytes,
		SerialOrUniqueID: selected.Identity.DisplaySerial(),
		Confirmed:        true,
	}

	badConfirmCases := []struct {
		name    string
		confirm Confirmation
	}{
		{
			name: "confirmed_false",
			confirm: Confirmation{
				Model:            validConfirm.Model,
				CapacityBytes:    validConfirm.CapacityBytes,
				SerialOrUniqueID: validConfirm.SerialOrUniqueID,
				Confirmed:        false,
			},
		},
		{
			name: "wrong_serial_or_unique_id",
			confirm: Confirmation{
				Model:            validConfirm.Model,
				CapacityBytes:    validConfirm.CapacityBytes,
				SerialOrUniqueID: "WRONG-SERIAL",
				Confirmed:        true,
			},
		},
		{
			name: "wrong_model",
			confirm: Confirmation{
				Model:            "Other Disk Model",
				CapacityBytes:    validConfirm.CapacityBytes,
				SerialOrUniqueID: validConfirm.SerialOrUniqueID,
				Confirmed:        true,
			},
		},
		{
			name: "wrong_capacity",
			confirm: Confirmation{
				Model:            validConfirm.Model,
				CapacityBytes:    validConfirm.CapacityBytes + 512,
				SerialOrUniqueID: validConfirm.SerialOrUniqueID,
				Confirmed:        true,
			},
		},
	}

	for _, tc := range badConfirmCases {
		t.Run(tc.name, func(t *testing.T) {
			opener := &fakeHandleOpener{}
			prober := &fakeDiskProber{drives: []discovery.DriveInfo{selected}}
			topo := &fakeTopologySource{}
			volAPI := &fakeVolumeAPI{}

			auth := NewAuthorizer(prober, topo, volumecontrol.NewManager(volAPI), opener)
			target, err := auth.AuthorizeAndOpen(context.Background(), selected, tc.confirm, nil)
			if err == nil || target != nil {
				t.Fatalf("%s: expected error and nil target, got (%+v, %v)", tc.name, target, err)
			}
			if len(opener.calls) != 0 {
				t.Fatalf("%s: opener must NOT be called, got %v", tc.name, opener.calls)
			}
			if len(volAPI.openCalls) != 0 {
				t.Fatalf("%s: volume API must NOT be called, got %v", tc.name, volAPI.openCalls)
			}
		})
	}

	t.Run("newly_protected_disk", func(t *testing.T) {
		opener := &fakeHandleOpener{}
		prober := &fakeDiskProber{drives: []discovery.DriveInfo{selected}}
		topo := &fakeTopologySource{
			snap: systemguard.TopologySnapshot{
				PagefileDisks: map[uint32]string{1: `E:\pagefile.sys`},
			},
		}
		volAPI := &fakeVolumeAPI{}

		auth := NewAuthorizer(prober, topo, volumecontrol.NewManager(volAPI), opener)
		target, err := auth.AuthorizeAndOpen(context.Background(), selected, validConfirm, nil)
		if err == nil || target != nil {
			t.Fatalf("expected error and nil target for newly protected disk, got (%+v, %v)", target, err)
		}
		if len(opener.calls) != 0 {
			t.Fatalf("opener must NOT be called on protected disk, got %v", opener.calls)
		}
		if len(volAPI.openCalls) != 0 {
			t.Fatalf("volumes must NOT be locked on protected disk, got %v", volAPI.openCalls)
		}
	})

	t.Run("global_topology_block", func(t *testing.T) {
		opener := &fakeHandleOpener{}
		prober := &fakeDiskProber{drives: []discovery.DriveInfo{selected}}
		topo := &fakeTopologySource{
			snap: systemguard.TopologySnapshot{
				EnumerationErr: errors.New("topology failed"),
			},
		}
		volAPI := &fakeVolumeAPI{}

		auth := NewAuthorizer(prober, topo, volumecontrol.NewManager(volAPI), opener)
		target, err := auth.AuthorizeAndOpen(context.Background(), selected, validConfirm, nil)
		if err == nil || target != nil {
			t.Fatalf("expected error and nil target on global topology block, got (%+v, %v)", target, err)
		}
		if len(opener.calls) != 0 {
			t.Fatalf("opener must NOT be called on global topology block, got %v", opener.calls)
		}
	})
}

func TestRunPreFlight_FailsAtEachEarlierCheckWithoutLocking(t *testing.T) {
	target := sampleDrive(1, "WDC WD2003FZEX", "WD-TARGET-1111", 2000398934016)
	volGUID := `\\?\Volume{11111111-1111-1111-1111-111111111111}\`

	t.Run("check1_enumerate_error", func(t *testing.T) {
		volAPI := &fakeVolumeAPI{}
		auth := NewAuthorizer(
			&fakeDiskProber{enumErr: errors.New("WMI unavailable")},
			&fakeTopologySource{},
			volumecontrol.NewManager(volAPI),
			&fakeHandleOpener{},
		)
		res, err := auth.RunPreFlight(context.Background(), target)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Passed || res.Lease != nil || res.Checks[0].Passed {
			t.Fatalf("expected check 1 failure, got %+v", res)
		}
		if len(volAPI.openCalls) != 0 {
			t.Fatalf("volumes must not be opened")
		}
	})

	t.Run("check2_target_missing", func(t *testing.T) {
		other := sampleDrive(1, "Different Drive", "OTHER-0000", 500107862016)
		volAPI := &fakeVolumeAPI{}
		auth := NewAuthorizer(
			&fakeDiskProber{drives: []discovery.DriveInfo{other}},
			&fakeTopologySource{},
			volumecontrol.NewManager(volAPI),
			&fakeHandleOpener{},
		)
		res, err := auth.RunPreFlight(context.Background(), target)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Passed || res.Lease != nil || !res.Checks[0].Passed || res.Checks[1].Passed {
			t.Fatalf("expected check 2 failure after check 1 pass, got %+v", res)
		}
		if len(volAPI.openCalls) != 0 {
			t.Fatalf("volumes must not be opened")
		}
	})

	t.Run("check4_protected_disk", func(t *testing.T) {
		volAPI := &fakeVolumeAPI{
			extents: []systemguard.VolumeExtent{
				{VolumeGUID: volGUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
			},
			handles: map[string]*fakeVolHandle{volGUID: {}},
		}
		auth := NewAuthorizer(
			&fakeDiskProber{
				drives: []discovery.DriveInfo{target},
				probes: map[string]discovery.RawDiskProbe{target.DevicePath: probeFromDrive(target)},
			},
			&fakeTopologySource{
				snap: systemguard.TopologySnapshot{
					VolumeExtents: volAPI.extents,
					PagefileDisks: map[uint32]string{1: `E:\pagefile.sys`},
				},
			},
			volumecontrol.NewManager(volAPI),
			&fakeHandleOpener{},
		)
		res, err := auth.RunPreFlight(context.Background(), target)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Passed || res.Lease != nil || !res.Checks[2].Passed || res.Checks[3].Passed || res.Checks[4].Passed {
			t.Fatalf("expected check 4 failure and check 5 skipped, got %+v", res)
		}
		if len(volAPI.openCalls) != 0 {
			t.Fatalf("volumes must not be opened when check 4 fails")
		}
		if res.ResolvedDrive.Eligibility != discovery.Protected {
			t.Fatalf("ResolvedDrive.Eligibility = %q, want %q on check 4 failure", res.ResolvedDrive.Eligibility, discovery.Protected)
		}
		if !strings.HasPrefix(res.ResolvedDrive.StatusLabel, "Protected") {
			t.Fatalf("ResolvedDrive.StatusLabel = %q, want Protected prefix", res.ResolvedDrive.StatusLabel)
		}
		if !strings.Contains(strings.ToLower(strings.Join(res.ResolvedDrive.BlockReasons, "; ")), "pagefile") {
			t.Fatalf("ResolvedDrive.BlockReasons = %v, want pagefile reason", res.ResolvedDrive.BlockReasons)
		}
	})

	t.Run("unique_id_only_and_vendor_prefixed_model", func(t *testing.T) {
		uidDrive := discovery.DriveInfo{
			DiskNumber: 2,
			DevicePath: `\\.\PHYSICALDRIVE2`,
			Identity: discovery.StableIdentity{
				UniqueID:      "eui.002538B511B01234",
				Model:         "Samsung SSD 990 PRO 1TB",
				CapacityBytes: 1000204886016,
				Bus:           discovery.BusNVMe,
				Media:         discovery.MediaNVMe,
			},
			Eligibility: discovery.EligibleNativeSanitize,
			StatusLabel: "Eligible · native sanitize",
		}
		probe := probeFromDrive(uidDrive)
		probe.Model = "NVMe Samsung SSD 990 PRO 1TB"

		volAPI := &fakeVolumeAPI{}
		auth := NewAuthorizer(
			&fakeDiskProber{
				drives: []discovery.DriveInfo{uidDrive},
				probes: map[string]discovery.RawDiskProbe{uidDrive.DevicePath: probe},
			},
			&fakeTopologySource{},
			volumecontrol.NewManager(volAPI),
			&fakeHandleOpener{},
		)
		res, err := auth.RunPreFlight(context.Background(), uidDrive)
		if err != nil || !res.Passed {
			t.Fatalf("RunPreFlight on UniqueID-only NVMe failed: res=%+v err=%v", res, err)
		}
		_ = res.Lease.Release()
	})

	t.Run("unique_id_only_via_vpd83_unique_ids_passes_and_mismatch_fails", func(t *testing.T) {
		uidDrive := discovery.DriveInfo{
			DiskNumber: 2,
			DevicePath: `\\.\PHYSICALDRIVE2`,
			Identity: discovery.StableIdentity{
				UniqueID:      "naa.50014EE265432100",
				Model:         "Crucial SSD",
				CapacityBytes: 500107862016,
				Bus:           discovery.BusSATA,
				Media:         discovery.MediaSSD,
			},
			NativeSanitizeSupported: true,
			NativeSanitizeMethod:    discovery.SanitizeSATADefault,
			Eligibility:             discovery.EligibleNativeSanitize,
			StatusLabel:             "Eligible · native sanitize",
		}

		// Probe reports IOCTLSerial == "" and UniqueID == "" with VPD 0x83 hex in UniqueIDs.
		probeMatch := discovery.RawDiskProbe{
			DiskNumber:         2,
			DevicePath:         uidDrive.DevicePath,
			Model:              "Crucial SSD",
			IOCTLSerial:        "",
			UniqueID:           "",
			UniqueIDs:          []string{"50014EE265432100"},
			IOCTLCapacityBytes: 500107862016,
			Bus:                discovery.BusSATA,
		}

		authPass := NewAuthorizer(
			&fakeDiskProber{
				drives: []discovery.DriveInfo{uidDrive},
				probes: map[string]discovery.RawDiskProbe{uidDrive.DevicePath: probeMatch},
			},
			&fakeTopologySource{},
			volumecontrol.NewManager(&fakeVolumeAPI{}),
			&fakeHandleOpener{},
		)
		resPass, err := authPass.RunPreFlight(context.Background(), uidDrive)
		if err != nil || !resPass.Passed {
			t.Fatalf("RunPreFlight with VPD83 UniqueIDs should pass, got res=%+v err=%v", resPass, err)
		}
		_ = resPass.Lease.Release()

		// Mismatched VPD 0x83 UniqueIDs must fail Check #3.
		probeMismatch := probeMatch
		probeMismatch.UniqueIDs = []string{"DEADBEEF00000000"}
		authFail := NewAuthorizer(
			&fakeDiskProber{
				drives: []discovery.DriveInfo{uidDrive},
				probes: map[string]discovery.RawDiskProbe{uidDrive.DevicePath: probeMismatch},
			},
			&fakeTopologySource{},
			volumecontrol.NewManager(&fakeVolumeAPI{}),
			&fakeHandleOpener{},
		)
		resFail, err := authFail.RunPreFlight(context.Background(), uidDrive)
		if err != nil || resFail.Passed || resFail.Checks[2].Passed {
			t.Fatalf("expected Check #3 failure on UniqueIDs mismatch, got res=%+v err=%v", resFail, err)
		}

		// Neither serial nor unique ID must fail closed at Check #3.
		probeEmpty := probeMatch
		probeEmpty.UniqueIDs = nil
		authEmpty := NewAuthorizer(
			&fakeDiskProber{
				drives: []discovery.DriveInfo{uidDrive},
				probes: map[string]discovery.RawDiskProbe{uidDrive.DevicePath: probeEmpty},
			},
			&fakeTopologySource{},
			volumecontrol.NewManager(&fakeVolumeAPI{}),
			&fakeHandleOpener{},
		)
		resEmpty, err := authEmpty.RunPreFlight(context.Background(), uidDrive)
		if err != nil || resEmpty.Passed || resEmpty.Checks[2].Passed {
			t.Fatalf("expected Check #3 failure when probe has no serial or unique ID, got res=%+v err=%v", resEmpty, err)
		}
	})
}

func TestAuthorizeAndOpen_ReusesValidExistingLeaseAndReleasesOnOpenFailure(t *testing.T) {
	selected := sampleDrive(1, "WDC WD2003FZEX", "WD-TARGET-1111", 2000398934016)
	volGUID := `\\?\Volume{11111111-1111-1111-1111-111111111111}\`
	confirm := Confirmation{
		Model:            selected.Identity.Model,
		CapacityBytes:    selected.Identity.CapacityBytes,
		SerialOrUniqueID: selected.Identity.DisplaySerial(),
		Confirmed:        true,
	}

	t.Run("reuses_same_disk_lease_and_cleanup_order_is_idempotent", func(t *testing.T) {
		var order []string
		volHandle := &fakeVolHandle{}
		setupVolAPI := &fakeVolumeAPI{
			extents: []systemguard.VolumeExtent{
				{VolumeGUID: volGUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
			},
			handles: map[string]*fakeVolHandle{volGUID: volHandle},
		}
		existingLease, err := volumecontrol.NewManager(setupVolAPI).LockAndDismount(1)
		if err != nil {
			t.Fatalf("setup LockAndDismount error: %v", err)
		}

		// Ensure Authorizer does NOT attempt a second LockAndDismount when reusing existingLease.
		spyVolAPI := &fakeVolumeAPI{
			listErr: errors.New("LockAndDismount should not be called when reusing existing lease"),
		}
		rawCloser := &fakeCloser{
			onClose: func() {
				order = append(order, fmt.Sprintf("rawClose:volClosed=%d", volHandle.closeCalls))
			},
		}
		auth := NewAuthorizer(
			&fakeDiskProber{drives: []discovery.DriveInfo{selected}},
			&fakeTopologySource{snap: systemguard.TopologySnapshot{VolumeExtents: setupVolAPI.extents}},
			volumecontrol.NewManager(spyVolAPI),
			&fakeHandleOpener{returnHandle: rawCloser},
		)

		target, err := auth.AuthorizeAndOpen(context.Background(), selected, confirm, existingLease)
		if err != nil {
			t.Fatalf("AuthorizeAndOpen unexpected error: %v", err)
		}
		if target.Lease != existingLease {
			t.Fatalf("expected existingLease to be reused")
		}
		if err := target.Cleanup(); err != nil {
			t.Fatalf("first Cleanup() error: %v", err)
		}
		if err := target.Cleanup(); err != nil {
			t.Fatalf("second Cleanup() error: %v", err)
		}
		if rawCloser.closeCalls != 1 || volHandle.closeCalls != 1 {
			t.Fatalf("closeCounts after double Cleanup = (raw=%d, vol=%d), want (1, 1)", rawCloser.closeCalls, volHandle.closeCalls)
		}
		if len(order) != 1 || order[0] != "rawClose:volClosed=0" {
			t.Fatalf("rawHandle must close BEFORE releasing volume lease, got %v", order)
		}
	})

	t.Run("releases_reused_lease_when_open_and_verify_fails", func(t *testing.T) {
		volHandle := &fakeVolHandle{}
		setupVolAPI := &fakeVolumeAPI{
			extents: []systemguard.VolumeExtent{
				{VolumeGUID: volGUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
			},
			handles: map[string]*fakeVolHandle{volGUID: volHandle},
		}
		existingLease, err := volumecontrol.NewManager(setupVolAPI).LockAndDismount(1)
		if err != nil {
			t.Fatalf("setup LockAndDismount error: %v", err)
		}

		auth := NewAuthorizer(
			&fakeDiskProber{drives: []discovery.DriveInfo{selected}},
			&fakeTopologySource{snap: systemguard.TopologySnapshot{VolumeExtents: setupVolAPI.extents}},
			volumecontrol.NewManager(setupVolAPI),
			&fakeHandleOpener{err: errors.New("serial mismatch on opened handle")},
		)

		target, err := auth.AuthorizeAndOpen(context.Background(), selected, confirm, existingLease)
		if err == nil || target != nil {
			t.Fatalf("expected error and nil target, got (%+v, %v)", target, err)
		}
		if volHandle.closeCalls != 1 || !existingLease.IsReleased() {
			t.Fatalf("reused lease must be released when OpenAndVerify fails (closeCalls=%d, released=%v)", volHandle.closeCalls, existingLease.IsReleased())
		}
	})
}

func TestAuthorizeAndOpen_RejectsAmbiguousDuplicateIdentityAndBlockedDrive(t *testing.T) {
	selected := sampleDrive(1, "WDC WD2003FZEX", "WD-TARGET-1111", 2000398934016)
	confirm := Confirmation{
		Model:            selected.Identity.Model,
		CapacityBytes:    selected.Identity.CapacityBytes,
		SerialOrUniqueID: selected.Identity.DisplaySerial(),
		Confirmed:        true,
	}

	t.Run("ambiguous_duplicate_identity", func(t *testing.T) {
		dup := sampleDrive(2, "WDC WD2003FZEX", "WD-TARGET-1111", 2000398934016)
		opener := &fakeHandleOpener{}
		auth := NewAuthorizer(
			&fakeDiskProber{drives: []discovery.DriveInfo{selected, dup}},
			&fakeTopologySource{},
			volumecontrol.NewManager(&fakeVolumeAPI{}),
			opener,
		)
		target, err := auth.AuthorizeAndOpen(context.Background(), selected, confirm, nil)
		if err == nil || target != nil {
			t.Fatalf("expected error on ambiguous duplicate drives, got (%+v, %v)", target, err)
		}
		if len(opener.calls) != 0 {
			t.Fatalf("opener must not be called on ambiguous identity")
		}
	})

	t.Run("blocked_eligibility_rejected", func(t *testing.T) {
		blocked := selected
		blocked.Eligibility = discovery.Blocked
		blocked.StatusLabel = "Blocked · read-only"
		blocked.BlockReasons = []string{"Drive is marked read-only"}
		opener := &fakeHandleOpener{}
		auth := NewAuthorizer(
			&fakeDiskProber{drives: []discovery.DriveInfo{blocked}},
			&fakeTopologySource{},
			volumecontrol.NewManager(&fakeVolumeAPI{}),
			opener,
		)
		target, err := auth.AuthorizeAndOpen(context.Background(), selected, confirm, nil)
		if err == nil || target != nil {
			t.Fatalf("expected error on blocked drive, got (%+v, %v)", target, err)
		}
		if len(opener.calls) != 0 {
			t.Fatalf("opener must not be called on blocked drive")
		}
	})
}

func TestAuthorizeAndOpen_RefreshesStaleSameDiskLeaseOnVolumeTopologyChange(t *testing.T) {
	selected := sampleDrive(1, "WDC WD2003FZEX", "WD-TARGET-1111", 2000398934016)
	vol1GUID := `\\?\Volume{11111111-1111-1111-1111-111111111111}\`
	vol2GUID := `\\?\Volume{22222222-2222-2222-2222-222222222222}\`
	confirm := Confirmation{
		Model:            selected.Identity.Model,
		CapacityBytes:    selected.Identity.CapacityBytes,
		SerialOrUniqueID: selected.Identity.DisplaySerial(),
		Confirmed:        true,
	}

	t.Run("zero_to_one_volume_on_same_disk_locks_new_volume", func(t *testing.T) {
		existingLease, err := volumecontrol.NewManager(&fakeVolumeAPI{}).LockAndDismount(1)
		if err != nil {
			t.Fatalf("setup 0-volume lease error: %v", err)
		}

		newHandle := &fakeVolHandle{}
		volAPI := &fakeVolumeAPI{
			extents: []systemguard.VolumeExtent{
				{VolumeGUID: vol1GUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
			},
			handles: map[string]*fakeVolHandle{vol1GUID: newHandle},
		}
		opener := &fakeHandleOpener{}

		auth := NewAuthorizer(
			&fakeDiskProber{drives: []discovery.DriveInfo{selected}},
			&fakeTopologySource{snap: systemguard.TopologySnapshot{VolumeExtents: volAPI.extents}},
			volumecontrol.NewManager(volAPI),
			opener,
		)

		target, err := auth.AuthorizeAndOpen(context.Background(), selected, confirm, existingLease)
		if err != nil {
			t.Fatalf("AuthorizeAndOpen unexpected error: %v", err)
		}
		if !existingLease.IsReleased() {
			t.Fatalf("old 0-volume lease must be released when a new volume appears")
		}
		if target.Lease == existingLease {
			t.Fatalf("expected fresh lease locking new volume, got stale existingLease")
		}
		if !reflect.DeepEqual(target.Lease.LockedVolumes, []string{vol1GUID}) {
			t.Fatalf("target.Lease.LockedVolumes = %v, want [%s]", target.Lease.LockedVolumes, vol1GUID)
		}
		if len(volAPI.openCalls) != 1 || volAPI.openCalls[0] != vol1GUID {
			t.Fatalf("expected LockAndDismount to open %s, got %v", vol1GUID, volAPI.openCalls)
		}
		if err := target.Cleanup(); err != nil {
			t.Fatalf("Cleanup error: %v", err)
		}
		if newHandle.closeCalls != 1 {
			t.Fatalf("newHandle.closeCalls = %d, want 1", newHandle.closeCalls)
		}
	})

	t.Run("one_to_two_volumes_on_same_disk_releases_old_and_locks_both", func(t *testing.T) {
		oldVol1 := &fakeVolHandle{}
		setupAPI := &fakeVolumeAPI{
			extents: []systemguard.VolumeExtent{
				{VolumeGUID: vol1GUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
			},
			handles: map[string]*fakeVolHandle{vol1GUID: oldVol1},
		}
		existingLease, err := volumecontrol.NewManager(setupAPI).LockAndDismount(1)
		if err != nil {
			t.Fatalf("setup 1-volume lease error: %v", err)
		}

		newVol1 := &fakeVolHandle{}
		newVol2 := &fakeVolHandle{}
		volAPI := &fakeVolumeAPI{
			extents: []systemguard.VolumeExtent{
				{VolumeGUID: vol1GUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
				{VolumeGUID: vol2GUID, MountPoint: `F:\`, DiskNumbers: []uint32{1}},
			},
			handles: map[string]*fakeVolHandle{vol1GUID: newVol1, vol2GUID: newVol2},
		}
		opener := &fakeHandleOpener{}

		auth := NewAuthorizer(
			&fakeDiskProber{drives: []discovery.DriveInfo{selected}},
			&fakeTopologySource{snap: systemguard.TopologySnapshot{VolumeExtents: volAPI.extents}},
			volumecontrol.NewManager(volAPI),
			opener,
		)

		target, err := auth.AuthorizeAndOpen(context.Background(), selected, confirm, existingLease)
		if err != nil {
			t.Fatalf("AuthorizeAndOpen unexpected error: %v", err)
		}
		if oldVol1.closeCalls != 1 || !existingLease.IsReleased() {
			t.Fatalf("existingLease must be released before re-locking (closeCalls=%d, released=%v)", oldVol1.closeCalls, existingLease.IsReleased())
		}
		if target.Lease == existingLease {
			t.Fatalf("expected fresh lease covering both volumes")
		}
		want := []string{vol1GUID, vol2GUID}
		if !reflect.DeepEqual(target.Lease.LockedVolumes, want) {
			t.Fatalf("target.Lease.LockedVolumes = %v, want %v", target.Lease.LockedVolumes, want)
		}
		_ = target.Cleanup()
		if newVol1.closeCalls != 1 || newVol2.closeCalls != 1 {
			t.Fatalf("new handles closeCalls = (%d, %d), want (1, 1)", newVol1.closeCalls, newVol2.closeCalls)
		}
	})

	t.Run("changed_volume_guid_on_same_disk_reacquires_lease", func(t *testing.T) {
		oldVol1 := &fakeVolHandle{}
		setupAPI := &fakeVolumeAPI{
			extents: []systemguard.VolumeExtent{
				{VolumeGUID: vol1GUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
			},
			handles: map[string]*fakeVolHandle{vol1GUID: oldVol1},
		}
		existingLease, err := volumecontrol.NewManager(setupAPI).LockAndDismount(1)
		if err != nil {
			t.Fatalf("setup lease error: %v", err)
		}

		newVol2 := &fakeVolHandle{}
		volAPI := &fakeVolumeAPI{
			extents: []systemguard.VolumeExtent{
				{VolumeGUID: vol2GUID, MountPoint: `F:\`, DiskNumbers: []uint32{1}},
			},
			handles: map[string]*fakeVolHandle{vol2GUID: newVol2},
		}
		auth := NewAuthorizer(
			&fakeDiskProber{drives: []discovery.DriveInfo{selected}},
			&fakeTopologySource{snap: systemguard.TopologySnapshot{VolumeExtents: volAPI.extents}},
			volumecontrol.NewManager(volAPI),
			&fakeHandleOpener{},
		)

		target, err := auth.AuthorizeAndOpen(context.Background(), selected, confirm, existingLease)
		if err != nil {
			t.Fatalf("AuthorizeAndOpen unexpected error: %v", err)
		}
		if oldVol1.closeCalls != 1 || !existingLease.IsReleased() {
			t.Fatalf("stale vol1 lease must be released")
		}
		if !reflect.DeepEqual(target.Lease.LockedVolumes, []string{vol2GUID}) {
			t.Fatalf("target.Lease.LockedVolumes = %v, want [%s]", target.Lease.LockedVolumes, vol2GUID)
		}
		_ = target.Cleanup()
		if newVol2.closeCalls != 1 {
			t.Fatalf("newVol2.closeCalls = %d, want 1", newVol2.closeCalls)
		}
	})
}

func TestAuthorizeAndOpen_ReleasesExistingLeaseOnPostConfirmationErrors(t *testing.T) {
	selected := sampleDrive(1, "WDC WD2003FZEX", "WD-TARGET-1111", 2000398934016)
	volGUID := `\\?\Volume{11111111-1111-1111-1111-111111111111}\`
	confirm := Confirmation{
		Model:            selected.Identity.Model,
		CapacityBytes:    selected.Identity.CapacityBytes,
		SerialOrUniqueID: selected.Identity.DisplaySerial(),
		Confirmed:        true,
	}

	makeExistingLease := func(t *testing.T) (*volumecontrol.VolumeLease, *fakeVolHandle) {
		t.Helper()
		vh := &fakeVolHandle{}
		setupAPI := &fakeVolumeAPI{
			extents: []systemguard.VolumeExtent{
				{VolumeGUID: volGUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
			},
			handles: map[string]*fakeVolHandle{volGUID: vh},
		}
		lease, err := volumecontrol.NewManager(setupAPI).LockAndDismount(1)
		if err != nil {
			t.Fatalf("setup LockAndDismount error: %v", err)
		}
		return lease, vh
	}

	t.Run("enumerate_error_releases_existing_lease", func(t *testing.T) {
		existingLease, vh := makeExistingLease(t)
		opener := &fakeHandleOpener{}
		auth := NewAuthorizer(
			&fakeDiskProber{enumErr: errors.New("WMI query failed")},
			&fakeTopologySource{},
			volumecontrol.NewManager(&fakeVolumeAPI{}),
			opener,
		)

		target, err := auth.AuthorizeAndOpen(context.Background(), selected, confirm, existingLease)
		if err == nil || target != nil {
			t.Fatalf("expected error and nil target, got (%+v, %v)", target, err)
		}
		if vh.closeCalls != 1 || !existingLease.IsReleased() {
			t.Fatalf("existingLease must be released on Enumerate failure (closeCalls=%d, released=%v)", vh.closeCalls, existingLease.IsReleased())
		}
		if len(opener.calls) != 0 {
			t.Fatalf("opener must not be called")
		}
	})

	t.Run("stale_disk_swap_releases_existing_lease", func(t *testing.T) {
		existingLease, vh := makeExistingLease(t)
		swapped := sampleDrive(1, "Seagate Barracuda", "ST-IMPOSTOR-9999", 500107862016)
		opener := &fakeHandleOpener{}
		auth := NewAuthorizer(
			&fakeDiskProber{drives: []discovery.DriveInfo{swapped}},
			&fakeTopologySource{},
			volumecontrol.NewManager(&fakeVolumeAPI{}),
			opener,
		)

		target, err := auth.AuthorizeAndOpen(context.Background(), selected, confirm, existingLease)
		if err == nil || target != nil {
			t.Fatalf("expected error and nil target, got (%+v, %v)", target, err)
		}
		if vh.closeCalls != 1 || !existingLease.IsReleased() {
			t.Fatalf("existingLease must be released on stale swap (closeCalls=%d, released=%v)", vh.closeCalls, existingLease.IsReleased())
		}
		if len(opener.calls) != 0 {
			t.Fatalf("opener must not be called")
		}
	})

	t.Run("newly_protected_disk_releases_existing_lease", func(t *testing.T) {
		existingLease, vh := makeExistingLease(t)
		opener := &fakeHandleOpener{}
		auth := NewAuthorizer(
			&fakeDiskProber{drives: []discovery.DriveInfo{selected}},
			&fakeTopologySource{
				snap: systemguard.TopologySnapshot{
					VolumeExtents: []systemguard.VolumeExtent{
						{VolumeGUID: volGUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
					},
					PagefileDisks: map[uint32]string{1: `E:\pagefile.sys`},
				},
			},
			volumecontrol.NewManager(&fakeVolumeAPI{}),
			opener,
		)

		target, err := auth.AuthorizeAndOpen(context.Background(), selected, confirm, existingLease)
		if err == nil || target != nil {
			t.Fatalf("expected error and nil target, got (%+v, %v)", target, err)
		}
		if vh.closeCalls != 1 || !existingLease.IsReleased() {
			t.Fatalf("existingLease must be released on protected disk (closeCalls=%d, released=%v)", vh.closeCalls, existingLease.IsReleased())
		}
		if len(opener.calls) != 0 {
			t.Fatalf("opener must not be called")
		}
	})
}

func TestRunPreFlight_SerialMatchAuthoritativeOverSyntheticWMIUniqueID(t *testing.T) {
	usbFlash := discovery.DriveInfo{
		DiskNumber: 1,
		DevicePath: `\\.\PHYSICALDRIVE1`,
		Identity: discovery.StableIdentity{
			Serial:        "047902743090",
			UniqueID:      `USBSTOR\DISK&VEN_&PROD_&REV_PMAP\0707395F1B7F4924&0:YellowBox`,
			Model:         "Generic Physical Disk",
			CapacityBytes: 8011120640,
			Bus:           discovery.BusUSB,
			Media:         discovery.MediaRemovableFlash,
		},
		LogicalSectorBytes:  512,
		PhysicalSectorBytes: 512,
		IsUSB:               true,
		IsRemovable:         true,
		Eligibility:         discovery.EligibleOverwrite,
		StatusLabel:         "Eligible · overwrite (USB flash)",
	}

	t.Run("matching_ioctl_serial_passes_even_with_vpd83_unique_ids_vs_synthetic_wmi_uid", func(t *testing.T) {
		probe := discovery.RawDiskProbe{
			DiskNumber:         1,
			DevicePath:         usbFlash.DevicePath,
			Model:              "", // STORAGE_DEVICE_DESCRIPTOR blank vendor/product on Disk 1
			IOCTLSerial:        "047902743090",
			UniqueID:           "50014ee2deadbeef",
			UniqueIDs:          []string{"50014ee2deadbeef"},
			IOCTLCapacityBytes: 8011120640,
			LogicalSectorBytes: 512,
			Bus:                discovery.BusUSB,
			RemovableMedia:     true,
		}
		auth := NewAuthorizer(
			&fakeDiskProber{
				drives: []discovery.DriveInfo{usbFlash},
				probes: map[string]discovery.RawDiskProbe{usbFlash.DevicePath: probe},
			},
			&fakeTopologySource{},
			volumecontrol.NewManager(&fakeVolumeAPI{}),
			&fakeHandleOpener{},
		)
		res, err := auth.RunPreFlight(context.Background(), usbFlash)
		if err != nil {
			t.Fatalf("RunPreFlight unexpected error: %v", err)
		}
		if !res.Passed || !res.Checks[2].Passed {
			t.Fatalf("expected Check #3 to pass when hardware serial matches despite synthetic WMI UniqueID vs VPD83 UniqueIDs, got %+v", res.Checks)
		}
		_ = res.Lease.Release()
	})

	t.Run("serial_mismatch_still_fails_closed", func(t *testing.T) {
		probeBadSerial := discovery.RawDiskProbe{
			DiskNumber:         1,
			DevicePath:         usbFlash.DevicePath,
			IOCTLSerial:        "999999999999",
			UniqueID:           `USBSTOR\DISK&VEN_&PROD_&REV_PMAP\0707395F1B7F4924&0:YellowBox`,
			UniqueIDs:          []string{"50014ee2deadbeef"},
			IOCTLCapacityBytes: 8011120640,
			LogicalSectorBytes: 512,
			Bus:                discovery.BusUSB,
			RemovableMedia:     true,
		}
		auth := NewAuthorizer(
			&fakeDiskProber{
				drives: []discovery.DriveInfo{usbFlash},
				probes: map[string]discovery.RawDiskProbe{usbFlash.DevicePath: probeBadSerial},
			},
			&fakeTopologySource{},
			volumecontrol.NewManager(&fakeVolumeAPI{}),
			&fakeHandleOpener{},
		)
		res, err := auth.RunPreFlight(context.Background(), usbFlash)
		if err != nil || res.Passed || res.Checks[2].Passed {
			t.Fatalf("expected Check #3 failure on serial mismatch, got res=%+v err=%v", res, err)
		}
	})

	t.Run("unique_id_only_drive_still_fails_when_unique_id_mismatches", func(t *testing.T) {
		uidOnly := usbFlash
		uidOnly.Identity.Serial = ""
		uidOnly.Identity.UniqueID = "naa.50014EE265432100"

		probeMismatch := discovery.RawDiskProbe{
			DiskNumber:         1,
			DevicePath:         uidOnly.DevicePath,
			IOCTLSerial:        "",
			UniqueID:           "50014ee2deadbeef",
			UniqueIDs:          []string{"50014ee2deadbeef"},
			IOCTLCapacityBytes: 8011120640,
			LogicalSectorBytes: 512,
			Bus:                discovery.BusUSB,
			RemovableMedia:     true,
		}
		auth := NewAuthorizer(
			&fakeDiskProber{
				drives: []discovery.DriveInfo{uidOnly},
				probes: map[string]discovery.RawDiskProbe{uidOnly.DevicePath: probeMismatch},
			},
			&fakeTopologySource{},
			volumecontrol.NewManager(&fakeVolumeAPI{}),
			&fakeHandleOpener{},
		)
		res, err := auth.RunPreFlight(context.Background(), uidOnly)
		if err != nil || res.Passed || res.Checks[2].Passed {
			t.Fatalf("expected Check #3 failure when expected.Serial is empty and UniqueID mismatches, got res=%+v err=%v", res, err)
		}
	})
}

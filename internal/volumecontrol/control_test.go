package volumecontrol

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"cleanslate/internal/systemguard"
)

func newFastTestManager(api VolumeAPI) *Manager {
	mgr := NewManager(api)
	mgr.sleepFn = func(time.Duration) {}
	return mgr
}

type fakeVolumeHandle struct {
	guid        string
	mu          sync.Mutex
	ops         []string
	lockErrs    []error // consumed on successive Lock() calls
	dismountErr error
	closeErr    error
	lockCalls   int
	closeCalls  int
}

func (h *fakeVolumeHandle) Lock() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ops = append(h.ops, "Lock")
	idx := h.lockCalls
	h.lockCalls++
	if idx < len(h.lockErrs) && h.lockErrs[idx] != nil {
		return h.lockErrs[idx]
	}
	return nil
}

func (h *fakeVolumeHandle) Dismount() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ops = append(h.ops, "Dismount")
	return h.dismountErr
}

func (h *fakeVolumeHandle) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ops = append(h.ops, "Close")
	h.closeCalls++
	return h.closeErr
}

type fakeVolumeAPI struct {
	extents      []systemguard.VolumeExtent
	listErr      error
	handles      map[string]*fakeVolumeHandle
	handleQueues map[string][]*fakeVolumeHandle
	openErrs     map[string]error
	openCalls    []string
}

func (a *fakeVolumeAPI) ListVolumeExtents() ([]systemguard.VolumeExtent, error) {
	if a.listErr != nil {
		return nil, a.listErr
	}
	return a.extents, nil
}

func (a *fakeVolumeAPI) OpenVolumeRW(guid string) (VolumeHandle, error) {
	a.openCalls = append(a.openCalls, guid)
	if err := a.openErrs[guid]; err != nil {
		return nil, err
	}
	if q := a.handleQueues[guid]; len(q) > 0 {
		h := q[0]
		a.handleQueues[guid] = q[1:]
		return h, nil
	}
	h, ok := a.handles[guid]
	if !ok {
		return nil, errors.New("unexpected volume open: " + guid)
	}
	return h, nil
}

func TestLockAndDismount_SuccessSequence(t *testing.T) {
	vol1GUID := `\\?\Volume{11111111-1111-1111-1111-111111111111}\`
	vol2GUID := `\\?\Volume{22222222-2222-2222-2222-222222222222}\`
	otherGUID := `\\?\Volume{00000000-0000-0000-0000-000000000000}\`

	h1 := &fakeVolumeHandle{guid: vol1GUID}
	h2 := &fakeVolumeHandle{guid: vol2GUID}
	hOther := &fakeVolumeHandle{guid: otherGUID}

	api := &fakeVolumeAPI{
		extents: []systemguard.VolumeExtent{
			{VolumeGUID: otherGUID, MountPoint: `C:\`, DiskNumbers: []uint32{0}},
			{VolumeGUID: vol1GUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
			{VolumeGUID: `\\?\Volume{cdrom}\`, MountPoint: `D:\`, BenignNonDisk: true, Err: errors.New("not ready")},
			{VolumeGUID: vol2GUID, MountPoint: `F:\`, DiskNumbers: []uint32{1}},
		},
		handles: map[string]*fakeVolumeHandle{
			vol1GUID:  h1,
			vol2GUID:  h2,
			otherGUID: hOther,
		},
	}

	mgr := newFastTestManager(api)
	lease, err := mgr.LockAndDismount(1)
	if err != nil {
		t.Fatalf("LockAndDismount(1) unexpected error: %v", err)
	}
	if lease == nil {
		t.Fatalf("LockAndDismount(1) returned nil lease")
	}
	if lease.DiskNumber != 1 {
		t.Fatalf("lease.DiskNumber = %d, want 1", lease.DiskNumber)
	}
	wantLocked := []string{vol1GUID, vol2GUID}
	if !reflect.DeepEqual(lease.LockedVolumes, wantLocked) {
		t.Fatalf("lease.LockedVolumes = %v, want %v", lease.LockedVolumes, wantLocked)
	}
	if len(hOther.ops) != 0 {
		t.Fatalf("disk 0 volume should not be touched, got ops: %v", hOther.ops)
	}

	// Fast path must Lock once, Dismount once, and NEVER call Lock twice on the same already-locked handle.
	wantPreReleaseOps := []string{"Lock", "Dismount"}
	if !reflect.DeepEqual(h1.ops, wantPreReleaseOps) {
		t.Fatalf("h1 ops before Release = %v, want %v", h1.ops, wantPreReleaseOps)
	}
	if !reflect.DeepEqual(h2.ops, wantPreReleaseOps) {
		t.Fatalf("h2 ops before Release = %v, want %v", h2.ops, wantPreReleaseOps)
	}

	if err := lease.Release(); err != nil {
		t.Fatalf("first Release() error: %v", err)
	}
	if h1.closeCalls != 1 || h2.closeCalls != 1 {
		t.Fatalf("closeCalls after first Release = (%d, %d), want (1, 1)", h1.closeCalls, h2.closeCalls)
	}

	// Second Release() must be idempotent and must not close handles again.
	if err := lease.Release(); err != nil {
		t.Fatalf("second Release() error: %v", err)
	}
	if h1.closeCalls != 1 || h2.closeCalls != 1 {
		t.Fatalf("closeCalls after second Release = (%d, %d), want (1, 1)", h1.closeCalls, h2.closeCalls)
	}
}

func TestLockAndDismount_RollsBackAlreadyLockedVolumesOnSecondFailure(t *testing.T) {
	vol1GUID := `\\?\Volume{11111111-1111-1111-1111-111111111111}\`
	vol2GUID := `\\?\Volume{22222222-2222-2222-2222-222222222222}\`

	h1 := &fakeVolumeHandle{guid: vol1GUID}
	busyErr := errors.New("FSCTL_LOCK_VOLUME: Access is denied")
	h2First := &fakeVolumeHandle{
		guid:     vol2GUID,
		lockErrs: []error{busyErr, busyErr, busyErr},
	}
	h2Second := &fakeVolumeHandle{
		guid:     vol2GUID,
		lockErrs: []error{busyErr, busyErr, busyErr},
	}

	api := &fakeVolumeAPI{
		extents: []systemguard.VolumeExtent{
			{VolumeGUID: vol1GUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
			{VolumeGUID: vol2GUID, MountPoint: `F:\`, DiskNumbers: []uint32{1}},
		},
		handles: map[string]*fakeVolumeHandle{
			vol1GUID: h1,
		},
		handleQueues: map[string][]*fakeVolumeHandle{
			vol2GUID: {h2First, h2Second},
		},
	}

	mgr := newFastTestManager(api)
	lease, err := mgr.LockAndDismount(1)
	if err == nil {
		t.Fatalf("LockAndDismount(1) expected error when second volume stays busy after forced dismount, got nil")
	}
	if !strings.Contains(err.Error(), "File Explorer") {
		t.Fatalf("expected actionable user guidance in error, got: %v", err)
	}
	if lease != nil {
		t.Fatalf("LockAndDismount(1) returned non-nil lease on failure: %+v", lease)
	}
	if h1.closeCalls != 1 {
		t.Fatalf("Volume 1 Close() call count = %d, want 1 (must roll back already locked handle)", h1.closeCalls)
	}
	if h2First.closeCalls != 1 || h2Second.closeCalls != 1 {
		t.Fatalf("Volume 2 Close() call counts = (%d, %d), want (1, 1)", h2First.closeCalls, h2Second.closeCalls)
	}

	t.Run("recovers_busy_volume_via_forced_dismount_then_fresh_lock", func(t *testing.T) {
		hv1 := &fakeVolumeHandle{guid: vol1GUID}
		hv2Busy := &fakeVolumeHandle{
			guid:     vol2GUID,
			lockErrs: []error{busyErr, busyErr, busyErr},
		}
		hv2Fresh := &fakeVolumeHandle{guid: vol2GUID}
		api2 := &fakeVolumeAPI{
			extents: api.extents,
			handles: map[string]*fakeVolumeHandle{
				vol1GUID: hv1,
			},
			handleQueues: map[string][]*fakeVolumeHandle{
				vol2GUID: {hv2Busy, hv2Fresh},
			},
		}
		lease2, err2 := newFastTestManager(api2).LockAndDismount(1)
		if err2 != nil || lease2 == nil {
			t.Fatalf("expected recovery success after forced dismount, got (%+v, %v)", lease2, err2)
		}
		wantBusyOps := []string{"Lock", "Lock", "Lock", "Dismount", "Close"}
		if !reflect.DeepEqual(hv2Busy.ops, wantBusyOps) {
			t.Fatalf("hv2Busy ops = %v, want %v", hv2Busy.ops, wantBusyOps)
		}
		wantFreshOps := []string{"Lock", "Dismount"}
		if !reflect.DeepEqual(hv2Fresh.ops, wantFreshOps) {
			t.Fatalf("hv2Fresh ops = %v, want %v", hv2Fresh.ops, wantFreshOps)
		}
		if err := lease2.Release(); err != nil {
			t.Fatalf("Release() error: %v", err)
		}
		if hv1.closeCalls != 1 || hv2Fresh.closeCalls != 1 {
			t.Fatalf("closeCalls after Release = (%d, %d), want (1, 1)", hv1.closeCalls, hv2Fresh.closeCalls)
		}
	})

	t.Run("recovers_transient_busy_volume_on_lock_retry", func(t *testing.T) {
		hv1 := &fakeVolumeHandle{
			guid:     vol1GUID,
			lockErrs: []error{busyErr, nil},
		}
		api3 := &fakeVolumeAPI{
			extents: []systemguard.VolumeExtent{
				{VolumeGUID: vol1GUID, MountPoint: `D:\`, DiskNumbers: []uint32{1}},
			},
			handles: map[string]*fakeVolumeHandle{vol1GUID: hv1},
		}
		lease3, err3 := newFastTestManager(api3).LockAndDismount(1)
		if err3 != nil || lease3 == nil {
			t.Fatalf("expected retry success, got (%+v, %v)", lease3, err3)
		}
		wantOps := []string{"Lock", "Lock", "Dismount"}
		if !reflect.DeepEqual(hv1.ops, wantOps) {
			t.Fatalf("hv1 ops = %v, want %v", hv1.ops, wantOps)
		}
		_ = lease3.Release()
	})
}

func TestLockAndDismount_FailsClosedOnUnresolvedExtent(t *testing.T) {
	vol1GUID := `\\?\Volume{11111111-1111-1111-1111-111111111111}\`
	badGUID := `\\?\Volume{99999999-9999-9999-9999-999999999999}\`

	t.Run("non_benign_extent_error", func(t *testing.T) {
		api := &fakeVolumeAPI{
			extents: []systemguard.VolumeExtent{
				{VolumeGUID: vol1GUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
				{VolumeGUID: badGUID, MountPoint: `Z:\`, BenignNonDisk: false, Err: errors.New("extent IOCTL failed")},
			},
			handles: map[string]*fakeVolumeHandle{
				vol1GUID: {guid: vol1GUID},
			},
		}

		lease, err := NewManager(api).LockAndDismount(1)
		if err == nil {
			t.Fatalf("expected fail-closed error on unresolved extent, got nil")
		}
		if lease != nil {
			t.Fatalf("expected nil lease on unresolved extent, got %+v", lease)
		}
		if len(api.openCalls) != 0 {
			t.Fatalf("OpenVolumeRW must NOT be called on unresolved extent, got %v", api.openCalls)
		}
	})

	t.Run("non_benign_zero_extents", func(t *testing.T) {
		api := &fakeVolumeAPI{
			extents: []systemguard.VolumeExtent{
				{VolumeGUID: vol1GUID, MountPoint: `E:\`, DiskNumbers: []uint32{1}},
				{VolumeGUID: badGUID, MountPoint: `Y:\`, BenignNonDisk: false, DiskNumbers: nil, Err: nil},
			},
			handles: map[string]*fakeVolumeHandle{
				vol1GUID: {guid: vol1GUID},
			},
		}

		lease, err := NewManager(api).LockAndDismount(1)
		if err == nil || lease != nil {
			t.Fatalf("expected error and nil lease on zero-extent non-benign volume, got (%+v, %v)", lease, err)
		}
		if len(api.openCalls) != 0 {
			t.Fatalf("OpenVolumeRW must NOT be called on unresolved extent, got %v", api.openCalls)
		}
	})

	t.Run("list_extents_error", func(t *testing.T) {
		api := &fakeVolumeAPI{
			listErr: errors.New("FindFirstVolume failed"),
		}
		lease, err := NewManager(api).LockAndDismount(1)
		if err == nil || lease != nil {
			t.Fatalf("expected error and nil lease when ListVolumeExtents fails, got (%+v, %v)", lease, err)
		}
		if len(api.openCalls) != 0 {
			t.Fatalf("OpenVolumeRW must NOT be called when ListVolumeExtents fails, got %v", api.openCalls)
		}
	})
}

func TestLockAndDismount_ZeroVolumesOnDiskReturnsEmptyLease(t *testing.T) {
	api := &fakeVolumeAPI{
		extents: []systemguard.VolumeExtent{
			{VolumeGUID: `\\?\Volume{00000000-0000-0000-0000-000000000000}\`, MountPoint: `C:\`, DiskNumbers: []uint32{0}},
		},
	}

	lease, err := NewManager(api).LockAndDismount(2)
	if err != nil {
		t.Fatalf("LockAndDismount(2) on raw disk unexpected error: %v", err)
	}
	if lease == nil {
		t.Fatalf("LockAndDismount(2) returned nil lease, want non-nil empty lease")
	}
	if lease.DiskNumber != 2 {
		t.Fatalf("lease.DiskNumber = %d, want 2", lease.DiskNumber)
	}
	if len(lease.LockedVolumes) != 0 {
		t.Fatalf("lease.LockedVolumes = %v, want empty", lease.LockedVolumes)
	}
	if len(api.openCalls) != 0 {
		t.Fatalf("OpenVolumeRW calls = %v, want none", api.openCalls)
	}
	if err := lease.Release(); err != nil {
		t.Fatalf("empty lease Release() error: %v", err)
	}
	if err := lease.Release(); err != nil {
		t.Fatalf("second empty lease Release() error: %v", err)
	}
}

func TestLockAndDismount_ConcurrentAndNilReleaseIdempotent(t *testing.T) {
	var nilLease *VolumeLease
	if err := nilLease.Release(); err != nil {
		t.Fatalf("nil lease Release() error = %v, want nil", err)
	}
	if !nilLease.IsReleased() {
		t.Fatalf("nil lease IsReleased() = false, want true")
	}

	volGUID := `\\?\Volume{33333333-3333-3333-3333-333333333333}\`
	h := &fakeVolumeHandle{guid: volGUID}
	api := &fakeVolumeAPI{
		extents: []systemguard.VolumeExtent{
			{VolumeGUID: volGUID, MountPoint: `G:\`, DiskNumbers: []uint32{3}},
			// Duplicate entry for same volume should be deduplicated.
			{VolumeGUID: `\\?\Volume{33333333-3333-3333-3333-333333333333}`, MountPoint: `G:\`, DiskNumbers: []uint32{3}},
		},
		handles: map[string]*fakeVolumeHandle{volGUID: h},
	}

	lease, err := NewManager(api).LockAndDismount(3)
	if err != nil {
		t.Fatalf("LockAndDismount(3) error: %v", err)
	}
	if len(lease.LockedVolumes) != 1 {
		t.Fatalf("LockedVolumes len = %d, want 1 (deduplicated)", len(lease.LockedVolumes))
	}
	if lease.IsReleased() {
		t.Fatalf("active lease IsReleased() = true, want false")
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- lease.Release()
		}()
	}
	wg.Wait()
	close(errs)

	for relErr := range errs {
		if relErr != nil {
			t.Fatalf("concurrent Release() error: %v", relErr)
		}
	}
	if h.closeCalls != 1 {
		t.Fatalf("closeCalls after 8 concurrent Release() = %d, want 1", h.closeCalls)
	}
	if !lease.IsReleased() {
		t.Fatalf("lease IsReleased() after Release() = false, want true")
	}
}

func TestLockAndDismount_RollsBackOnOpenOrDismountFailure(t *testing.T) {
	vol1GUID := `\\?\Volume{11111111-1111-1111-1111-111111111111}\`
	vol2GUID := `\\?\Volume{22222222-2222-2222-2222-222222222222}\`

	t.Run("dismount_failure_closes_both_handles", func(t *testing.T) {
		h1 := &fakeVolumeHandle{guid: vol1GUID}
		h2 := &fakeVolumeHandle{guid: vol2GUID, dismountErr: errors.New("dismount failed")}
		api := &fakeVolumeAPI{
			extents: []systemguard.VolumeExtent{
				{VolumeGUID: vol1GUID, DiskNumbers: []uint32{1}},
				{VolumeGUID: vol2GUID, DiskNumbers: []uint32{1}},
			},
			handles: map[string]*fakeVolumeHandle{vol1GUID: h1, vol2GUID: h2},
		}
		lease, err := NewManager(api).LockAndDismount(1)
		if err == nil || lease != nil {
			t.Fatalf("expected error and nil lease on Dismount failure, got (%+v, %v)", lease, err)
		}
		if h1.closeCalls != 1 || h2.closeCalls != 1 {
			t.Fatalf("closeCalls = (%d, %d), want (1, 1)", h1.closeCalls, h2.closeCalls)
		}
	})

	t.Run("open_failure_closes_previous_handle", func(t *testing.T) {
		h1 := &fakeVolumeHandle{guid: vol1GUID}
		api := &fakeVolumeAPI{
			extents: []systemguard.VolumeExtent{
				{VolumeGUID: vol1GUID, DiskNumbers: []uint32{1}},
				{VolumeGUID: vol2GUID, DiskNumbers: []uint32{1}},
			},
			handles:  map[string]*fakeVolumeHandle{vol1GUID: h1},
			openErrs: map[string]error{vol2GUID: errors.New("sharing violation")},
		}
		lease, err := NewManager(api).LockAndDismount(1)
		if err == nil || lease != nil {
			t.Fatalf("expected error and nil lease on OpenVolumeRW failure, got (%+v, %v)", lease, err)
		}
		if h1.closeCalls != 1 {
			t.Fatalf("h1.closeCalls = %d, want 1", h1.closeCalls)
		}
	})
}

func TestTrimVolumeTrailingSlash(t *testing.T) {
	got := trimVolumeTrailingSlash(`  \\?\Volume{12345678-1234-1234-1234-1234567890ab}\  `)
	want := `\\?\Volume{12345678-1234-1234-1234-1234567890ab}`
	if got != want {
		t.Fatalf("trimVolumeTrailingSlash = %q, want %q", got, want)
	}
}

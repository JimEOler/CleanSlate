package gui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"cleanslate/internal/discovery"
	"cleanslate/internal/platform"
	"cleanslate/internal/systemguard"
	"cleanslate/internal/volumecontrol"
	"cleanslate/internal/wipeengine"
)

type fakePlatformService struct {
	elevated    bool
	elevatedErr error
	relaunchErr error
	relaunchCnt int
	host        platform.HostStatus
}

func (f *fakePlatformService) IsElevated() (bool, error) {
	return f.elevated, f.elevatedErr
}

func (f *fakePlatformService) RelaunchElevated() error {
	f.relaunchCnt++
	return f.relaunchErr
}

func (f *fakePlatformService) HostInfo() platform.HostStatus {
	return f.host
}

type fakeDiskProber struct {
	mu         sync.Mutex
	drives     []discovery.DriveInfo
	enumErr    error
	enumHook   func(call int)
	enumCalls  int
	probes     map[string]discovery.RawDiskProbe
	probeErr   error
	probeHook  func(call int)
	probeCalls int
}

func (f *fakeDiskProber) Enumerate(ctx context.Context) ([]discovery.DriveInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.enumCalls++
	call := f.enumCalls
	hook := f.enumHook
	f.mu.Unlock()
	if hook != nil {
		hook(call)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.enumErr != nil {
		return nil, f.enumErr
	}
	out := make([]discovery.DriveInfo, len(f.drives))
	copy(out, f.drives)
	return out, nil
}

func (f *fakeDiskProber) ProbeDevicePath(ctx context.Context, devicePath string) (discovery.RawDiskProbe, error) {
	if err := ctx.Err(); err != nil {
		return discovery.RawDiskProbe{}, err
	}
	f.mu.Lock()
	f.probeCalls++
	call := f.probeCalls
	hook := f.probeHook
	f.mu.Unlock()
	if hook != nil {
		hook(call)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.probeErr != nil {
		return discovery.RawDiskProbe{}, f.probeErr
	}
	if p, ok := f.probes[devicePath]; ok {
		return p, nil
	}
	return discovery.RawDiskProbe{}, errors.New("probe not found")
}

func (f *fakeDiskProber) EnumCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.enumCalls
}

type fakeTopologySource struct {
	mu    sync.Mutex
	snap  systemguard.TopologySnapshot
	err   error
	calls int
}

func (f *fakeTopologySource) Snapshot(ctx context.Context) (systemguard.TopologySnapshot, error) {
	if err := ctx.Err(); err != nil {
		return systemguard.TopologySnapshot{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return systemguard.TopologySnapshot{}, f.err
	}
	return f.snap, nil
}

type fakeVolumeHandle struct {
	mu            sync.Mutex
	lockCalls     int
	dismountCalls int
	closed        bool
}

func (h *fakeVolumeHandle) Lock() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lockCalls++
	return nil
}

func (h *fakeVolumeHandle) Dismount() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dismountCalls++
	return nil
}

func (h *fakeVolumeHandle) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	return nil
}

func (h *fakeVolumeHandle) IsClosed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closed
}

type fakeVolumeAPI struct {
	mu      sync.Mutex
	extents []systemguard.VolumeExtent
	handles []*fakeVolumeHandle
	openErr error
}

func (a *fakeVolumeAPI) ListVolumeExtents() ([]systemguard.VolumeExtent, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]systemguard.VolumeExtent, len(a.extents))
	copy(out, a.extents)
	return out, nil
}

func (a *fakeVolumeAPI) OpenVolumeRW(guid string) (volumecontrol.VolumeHandle, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.openErr != nil {
		return nil, a.openErr
	}
	h := &fakeVolumeHandle{}
	a.handles = append(a.handles, h)
	return h, nil
}

func (a *fakeVolumeAPI) Handles() []*fakeVolumeHandle {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]*fakeVolumeHandle, len(a.handles))
	copy(out, a.handles)
	return out
}

type fakeRawDisk struct {
	mu            sync.Mutex
	data          []byte
	sectorBytes   uint32
	closed        bool
	flushCalls    int
	sanitizeCalls int
	sanitizeErr   error
	writeHook     func(off int64, p []byte)
	sanitizeHook  func()
}

func newFakeRawDisk(sizeBytes int, sectorBytes uint32) *fakeRawDisk {
	buf := make([]byte, sizeBytes)
	for i := range buf {
		buf[i] = 0xAA
	}
	return &fakeRawDisk{
		data:        buf,
		sectorBytes: sectorBytes,
	}
}

func (d *fakeRawDisk) SizeBytes() uint64 {
	return uint64(len(d.data))
}

func (d *fakeRawDisk) LogicalSectorBytes() uint32 {
	return d.sectorBytes
}

func (d *fakeRawDisk) WriteAt(p []byte, off int64) (int, error) {
	if d.writeHook != nil {
		d.writeHook(off, p)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, errors.New("disk closed")
	}
	if off < 0 || int(off)+len(p) > len(d.data) {
		return 0, io.EOF
	}
	copy(d.data[off:], p)
	return len(p), nil
}

func (d *fakeRawDisk) ReadAt(p []byte, off int64) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, errors.New("disk closed")
	}
	if off < 0 || int(off)+len(p) > len(d.data) {
		return 0, io.EOF
	}
	copy(p, d.data[off:int(off)+len(p)])
	return len(p), nil
}

func (d *fakeRawDisk) Flush() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.flushCalls++
	return nil
}

func (d *fakeRawDisk) ReinitializeMedia(method discovery.SanitizeMethod, timeoutSec uint32, disallowUnrestrictedExit bool) error {
	if d.sanitizeHook != nil {
		d.sanitizeHook()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sanitizeCalls++
	return d.sanitizeErr
}

func (d *fakeRawDisk) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	return nil
}

func (d *fakeRawDisk) IsClosed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closed
}

type fakeHandleOpener struct {
	mu       sync.Mutex
	disk     wipeengine.RawDisk
	err      error
	calls    int
	lastDev  string
	openHook func(call int)
}

func (o *fakeHandleOpener) OpenAndVerify(ctx context.Context, devicePath string, expected discovery.StableIdentity) (io.Closer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	o.mu.Lock()
	o.calls++
	call := o.calls
	o.lastDev = devicePath
	hook := o.openHook
	o.mu.Unlock()
	if hook != nil {
		hook(call)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return nil, o.err
	}
	return o.disk, nil
}

func (o *fakeHandleOpener) Calls() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.calls
}

type emittedEvent struct {
	name string
	data any
}

type fakeRuntimeBridge struct {
	mu            sync.Mutex
	events        []emittedEvent
	completeCh    chan WipeCompletePayload
	savePath      string
	saveErr       error
	lastSaveName  string
	clipboardText string
	clipboardErr  error
	quitCalls     int
}

func newFakeRuntimeBridge() *fakeRuntimeBridge {
	return &fakeRuntimeBridge{
		completeCh: make(chan WipeCompletePayload, 4),
	}
}

func (r *fakeRuntimeBridge) Emit(event string, data any) {
	r.mu.Lock()
	r.events = append(r.events, emittedEvent{name: event, data: data})
	r.mu.Unlock()

	if event == EventWipeComplete {
		if payload, ok := data.(WipeCompletePayload); ok {
			r.completeCh <- payload
		}
	}
}

func (r *fakeRuntimeBridge) SaveFileDialog(defaultFilename string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastSaveName = defaultFilename
	return r.savePath, r.saveErr
}

func (r *fakeRuntimeBridge) ClipboardSetText(text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.clipboardErr != nil {
		return r.clipboardErr
	}
	r.clipboardText = text
	return nil
}

func (r *fakeRuntimeBridge) Quit() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.quitCalls++
}

func (r *fakeRuntimeBridge) ProgressEvents() []wipeengine.WipeProgress {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []wipeengine.WipeProgress
	for _, ev := range r.events {
		if ev.name == EventWipeProgress {
			if p, ok := ev.data.(wipeengine.WipeProgress); ok {
				out = append(out, p)
			}
		}
	}
	return out
}

func (r *fakeRuntimeBridge) CloseBlockedEvents() []WipeCloseBlockedPayload {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []WipeCloseBlockedPayload
	for _, ev := range r.events {
		if ev.name == EventWipeCloseBlocked {
			if p, ok := ev.data.(WipeCloseBlockedPayload); ok {
				out = append(out, p)
			}
		}
	}
	return out
}

type testAllocator struct{}

func (testAllocator) Alloc(size int) ([]byte, func(), error) {
	buf := make([]byte, size)
	return buf, func() {}, nil
}

func supportedHost() platform.HostStatus {
	return platform.HostStatus{
		OSName:      "Windows 11",
		Build:       26100,
		Arch:        "amd64",
		CPUVendor:   "AuthenticAMD",
		SupportedOS: true,
		IsAMD:       true,
	}
}

func sampleHDDDrive() discovery.DriveInfo {
	return discovery.DriveInfo{
		DiskNumber:          1,
		DevicePath:          `\\.\PHYSICALDRIVE1`,
		LogicalSectorBytes:  512,
		PhysicalSectorBytes: 4096,
		SpindleRPM:          7200,
		Identity: discovery.StableIdentity{
			Model:         "WDC WD10EZEX",
			Serial:        "WD-123456",
			CapacityBytes: 4096,
			Bus:           discovery.BusSATA,
			Media:         discovery.MediaHDD,
		},
		Volumes: []discovery.VolumeSummary{
			{
				GUID:       `\\?\Volume{11111111-1111-1111-1111-111111111111}\`,
				MountPoint: `E:\`,
				Label:      "Scratch",
				FileSystem: "NTFS",
				SizeBytes:  4096,
			},
		},
		Eligibility: discovery.EligibleOverwrite,
		StatusLabel: "Eligible · HDD overwrite",
	}
}

func sampleNVMeDrive() discovery.DriveInfo {
	return discovery.DriveInfo{
		DiskNumber:          2,
		DevicePath:          `\\.\PHYSICALDRIVE2`,
		LogicalSectorBytes:  512,
		PhysicalSectorBytes: 512,
		Identity: discovery.StableIdentity{
			Model:         "Samsung SSD 990 PRO",
			Serial:        "S711NX0T12345",
			CapacityBytes: 8192,
			Bus:           discovery.BusNVMe,
			Media:         discovery.MediaNVMe,
		},
		NativeSanitizeSupported: true,
		NativeSanitizeMethod:    discovery.SanitizeBlockErase,
		Eligibility:             discovery.EligibleNativeSanitize,
		StatusLabel:             "Eligible · Device-native sanitize",
	}
}

func newTestFixture(hdd discovery.DriveInfo, rawDisk *fakeRawDisk) (*App, *fakePlatformService, *fakeDiskProber, *fakeVolumeAPI, *fakeHandleOpener, *fakeRuntimeBridge) {
	plat := &fakePlatformService{
		elevated: true,
		host:     supportedHost(),
	}
	prober := &fakeDiskProber{
		drives: []discovery.DriveInfo{hdd},
		probes: map[string]discovery.RawDiskProbe{
			hdd.DevicePath: {
				DiskNumber:         hdd.DiskNumber,
				DevicePath:         hdd.DevicePath,
				Model:              hdd.Identity.Model,
				IOCTLSerial:        hdd.Identity.Serial,
				UniqueID:           hdd.Identity.UniqueID,
				IOCTLCapacityBytes: hdd.Identity.CapacityBytes,
				LogicalSectorBytes: hdd.LogicalSectorBytes,
				Bus:                hdd.Identity.Bus,
			},
		},
	}
	volGUID := `\\?\Volume{11111111-1111-1111-1111-111111111111}\`
	volMount := `E:\`
	extents := []systemguard.VolumeExtent{
		{
			VolumeGUID:  volGUID,
			MountPoint:  volMount,
			DiskNumbers: []uint32{hdd.DiskNumber},
		},
	}
	topo := &fakeTopologySource{
		snap: systemguard.TopologySnapshot{
			VolumeExtents:      extents,
			TotalMappedVolumes: 1,
		},
	}
	volAPI := &fakeVolumeAPI{
		extents: extents,
	}
	vols := volumecontrol.NewManager(volAPI)
	opener := &fakeHandleOpener{disk: rawDisk}
	rt := newFakeRuntimeBridge()
	fixedNow := time.Date(2026, 11, 28, 14, 22, 8, 0, time.UTC)

	app := NewApp(Dependencies{
		Platform: plat,
		Prober:   prober,
		Topology: topo,
		Volumes:  vols,
		Opener:   opener,
		Runtime:  rt,
		Now:      func() time.Time { return fixedNow },
		OverwriteOpts: wipeengine.OverwriteOptions{
			ChunkSize:        512,
			Allocator:        testAllocator{},
			ProgressInterval: time.Nanosecond,
		},
	})
	app.Startup(context.Background())
	return app, plat, prober, volAPI, opener, rt
}

func TestApp_NonElevatedStartupBlocksDriveScan(t *testing.T) {
	hdd := sampleHDDDrive()
	raw := newFakeRawDisk(4096, 512)
	app, plat, prober, _, opener, _ := newTestFixture(hdd, raw)
	plat.elevated = false

	state := app.GetStartupState()
	if state.Elevated {
		t.Fatalf("expected Elevated=false, got true")
	}
	if state.ToolVersion != ToolVersion {
		t.Fatalf("expected ToolVersion=%q, got %q", ToolVersion, state.ToolVersion)
	}

	if _, err := app.ScanDrives(); err == nil {
		t.Fatalf("expected ScanDrives to refuse when not elevated")
	} else if !strings.Contains(strings.ToLower(err.Error()), "admin") && !strings.Contains(strings.ToLower(err.Error()), "elevat") {
		t.Fatalf("expected elevation error, got: %v", err)
	}
	if prober.EnumCallCount() != 0 {
		t.Fatalf("expected 0 prober.Enumerate calls when not elevated, got %d", prober.EnumCallCount())
	}

	if _, err := app.RunSafetyChecks(hdd.DiskNumber, wipeengine.MethodLevel1); err == nil {
		t.Fatalf("expected RunSafetyChecks to refuse when not elevated")
	}
	if err := app.StartWipe(StartWipeRequest{
		DiskNumber:              hdd.DiskNumber,
		Method:                  wipeengine.MethodLevel1,
		ConfirmModel:            hdd.Identity.Model,
		ConfirmCapacityBytes:    hdd.Identity.CapacityBytes,
		ConfirmSerialOrUniqueID: hdd.Identity.Serial,
		Confirmed:               true,
	}); err == nil {
		t.Fatalf("expected StartWipe to refuse when not elevated")
	}
	if prober.EnumCallCount() != 0 {
		t.Fatalf("expected 0 prober.Enumerate calls across blocked operations, got %d", prober.EnumCallCount())
	}
	if opener.Calls() != 0 {
		t.Fatalf("expected 0 handle opener calls when not elevated, got %d", opener.Calls())
	}
}

func TestApp_UnsupportedOSBlocksScanAndWipe(t *testing.T) {
	hdd := sampleHDDDrive()
	raw := newFakeRawDisk(4096, 512)
	app, plat, prober, _, opener, _ := newTestFixture(hdd, raw)
	plat.host = platform.EvaluateHost(19045, "amd64", "AuthenticAMD")

	state := app.GetStartupState()
	if state.Host.SupportedOS {
		t.Fatalf("expected SupportedOS=false for build 19045")
	}

	if _, err := app.ScanDrives(); err == nil || !strings.Contains(err.Error(), plat.host.BlockReason) {
		t.Fatalf("expected ScanDrives to return BlockReason %q, got %v", plat.host.BlockReason, err)
	}
	if _, err := app.RunSafetyChecks(hdd.DiskNumber, wipeengine.MethodLevel1); err == nil || !strings.Contains(err.Error(), plat.host.BlockReason) {
		t.Fatalf("expected RunSafetyChecks to return BlockReason %q, got %v", plat.host.BlockReason, err)
	}
	if err := app.StartWipe(StartWipeRequest{
		DiskNumber:              hdd.DiskNumber,
		Method:                  wipeengine.MethodLevel1,
		ConfirmModel:            hdd.Identity.Model,
		ConfirmCapacityBytes:    hdd.Identity.CapacityBytes,
		ConfirmSerialOrUniqueID: hdd.Identity.Serial,
		Confirmed:               true,
	}); err == nil || !strings.Contains(err.Error(), plat.host.BlockReason) {
		t.Fatalf("expected StartWipe to return BlockReason %q, got %v", plat.host.BlockReason, err)
	}
	if prober.EnumCallCount() != 0 || opener.Calls() != 0 {
		t.Fatalf("expected no disk probing or handle opening on unsupported OS (enum=%d, opener=%d)", prober.EnumCallCount(), opener.Calls())
	}
}

func TestApp_CancelPreFlightReleasesHeldVolumeLease(t *testing.T) {
	hdd := sampleHDDDrive()
	raw := newFakeRawDisk(4096, 512)
	app, _, _, volAPI, _, _ := newTestFixture(hdd, raw)

	scanRes, err := app.ScanDrives()
	if err != nil {
		t.Fatalf("ScanDrives failed: %v", err)
	}
	if len(scanRes.Drives) != 1 || scanRes.MappedVolumeCount != 1 {
		t.Fatalf("unexpected scan result: %+v", scanRes)
	}

	pre1, err := app.RunSafetyChecks(hdd.DiskNumber, wipeengine.MethodLevel1)
	if err != nil {
		t.Fatalf("RunSafetyChecks failed: %v", err)
	}
	if !pre1.Passed || len(pre1.Checks) != 5 {
		t.Fatalf("expected 5 passing checks, got %+v", pre1)
	}
	handles := volAPI.Handles()
	if len(handles) != 1 || handles[0].IsClosed() {
		t.Fatalf("expected 1 open held volume lease handle, got %+v", handles)
	}

	if err := app.CancelPreFlight(); err != nil {
		t.Fatalf("CancelPreFlight failed: %v", err)
	}
	if !handles[0].IsClosed() {
		t.Fatalf("expected CancelPreFlight to release held volume lease immediately")
	}

	// Acquire again, then verify Shutdown() releases held lease cleanly.
	pre2, err := app.RunSafetyChecks(hdd.DiskNumber, wipeengine.MethodLevel1)
	if err != nil || !pre2.Passed {
		t.Fatalf("second RunSafetyChecks failed: err=%v res=%+v", err, pre2)
	}
	handles = volAPI.Handles()
	if len(handles) != 2 || handles[1].IsClosed() {
		t.Fatalf("expected second open volume lease handle, got %+v", handles)
	}

	app.Shutdown(context.Background())
	if !handles[1].IsClosed() {
		t.Fatalf("expected Shutdown to release held volume lease immediately")
	}
}

func TestApp_StartWipeRunsAsyncEmitsProgressAndCompleteAndLocksClose(t *testing.T) {
	hdd := sampleHDDDrive()
	raw := newFakeRawDisk(4096, 512)

	writeStarted := make(chan struct{})
	proceedWrite := make(chan struct{})
	var startOnce sync.Once
	raw.writeHook = func(_ int64, _ []byte) {
		startOnce.Do(func() {
			close(writeStarted)
			<-proceedWrite
		})
	}

	app, _, _, volAPI, _, rt := newTestFixture(hdd, raw)
	if _, err := app.ScanDrives(); err != nil {
		t.Fatalf("ScanDrives failed: %v", err)
	}
	pre, err := app.RunSafetyChecks(hdd.DiskNumber, wipeengine.MethodLevel1)
	if err != nil || !pre.Passed {
		t.Fatalf("RunSafetyChecks failed: err=%v pre=%+v", err, pre)
	}

	req := StartWipeRequest{
		DiskNumber:              hdd.DiskNumber,
		Method:                  wipeengine.MethodLevel1,
		ConfirmModel:            hdd.Identity.Model,
		ConfirmCapacityBytes:    hdd.Identity.CapacityBytes,
		ConfirmSerialOrUniqueID: hdd.Identity.Serial,
		Confirmed:               true,
	}
	if err := app.StartWipe(req); err != nil {
		t.Fatalf("StartWipe failed: %v", err)
	}

	select {
	case <-writeStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for async wipe to start writing")
	}

	if app.CanClose() {
		t.Fatalf("expected CanClose()==false while wipe is running")
	}
	if !app.BeforeClose(context.Background()) {
		t.Fatalf("expected BeforeClose()==true (prevent close) while wipe is running")
	}

	close(proceedWrite)

	var payload WipeCompletePayload
	select {
	case payload = <-rt.completeCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for wipe:complete event")
	}

	if payload.Result.Outcome != wipeengine.OutcomeCompleted {
		t.Fatalf("expected completed outcome, got %+v", payload.Result)
	}
	if payload.Report.Outcome != "COMPLETED" || payload.Report.PlainText == "" {
		t.Fatalf("expected COMPLETED report with plainText, got %+v", payload.Report)
	}
	if len(rt.ProgressEvents()) == 0 {
		t.Fatalf("expected wipe:progress events during wipe")
	}
	if !app.CanClose() {
		t.Fatalf("expected CanClose()==true after wipe completion")
	}
	if app.BeforeClose(context.Background()) {
		t.Fatalf("expected BeforeClose()==false after wipe completion")
	}
	if !raw.IsClosed() {
		t.Fatalf("expected raw disk handle to be closed via defer after completion")
	}
	for i, h := range volAPI.Handles() {
		if !h.IsClosed() {
			t.Fatalf("expected volume lease handle %d to be released after completion", i)
		}
	}

	lastRes, err := app.GetLastResult()
	if err != nil {
		t.Fatalf("GetLastResult failed: %v", err)
	}
	if lastRes.Report.PlainText != payload.Report.PlainText {
		t.Fatalf("GetLastResult plainText mismatch")
	}

	if err := app.CopyReport(); err != nil {
		t.Fatalf("CopyReport failed: %v", err)
	}
	if rt.clipboardText != payload.Report.PlainText {
		t.Fatalf("CopyReport wrote wrong clipboard text")
	}

	outPath := filepath.Join(t.TempDir(), "cleanslate-report.txt")
	rt.savePath = outPath
	savedPath, err := app.SaveReport()
	if err != nil {
		t.Fatalf("SaveReport failed: %v", err)
	}
	if savedPath != outPath {
		t.Fatalf("expected savedPath=%q, got %q", outPath, savedPath)
	}
	gotBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("ReadFile(%q) failed: %v", outPath, err)
	}
	if string(gotBytes) != payload.Report.PlainText {
		t.Fatalf("saved file content mismatch")
	}
}

func TestApp_StartWipeRejectsConcurrentWipeOrMismatchedConfirmation(t *testing.T) {
	hdd := sampleHDDDrive()
	raw := newFakeRawDisk(4096, 512)

	writeStarted := make(chan struct{})
	proceedWrite := make(chan struct{})
	var startOnce sync.Once
	raw.writeHook = func(_ int64, _ []byte) {
		startOnce.Do(func() {
			close(writeStarted)
			<-proceedWrite
		})
	}

	app, _, _, volAPI, opener, rt := newTestFixture(hdd, raw)
	if _, err := app.ScanDrives(); err != nil {
		t.Fatalf("ScanDrives failed: %v", err)
	}

	// Unchecked confirmation checkbox must fail synchronously without opening raw handle.
	if err := app.StartWipe(StartWipeRequest{
		DiskNumber:              hdd.DiskNumber,
		Method:                  wipeengine.MethodLevel1,
		ConfirmModel:            hdd.Identity.Model,
		ConfirmCapacityBytes:    hdd.Identity.CapacityBytes,
		ConfirmSerialOrUniqueID: hdd.Identity.Serial,
		Confirmed:               false,
	}); err == nil {
		t.Fatalf("expected StartWipe to reject Confirmed=false")
	}

	// Mismatched serial must fail synchronously without opening raw handle.
	if err := app.StartWipe(StartWipeRequest{
		DiskNumber:              hdd.DiskNumber,
		Method:                  wipeengine.MethodLevel1,
		ConfirmModel:            hdd.Identity.Model,
		ConfirmCapacityBytes:    hdd.Identity.CapacityBytes,
		ConfirmSerialOrUniqueID: "WRONG-SERIAL",
		Confirmed:               true,
	}); err == nil {
		t.Fatalf("expected StartWipe to reject mismatched serial")
	}

	// Incompatible method on HDD must fail synchronously without opening raw handle.
	if err := app.StartWipe(StartWipeRequest{
		DiskNumber:              hdd.DiskNumber,
		Method:                  wipeengine.MethodNativeSanitize,
		ConfirmModel:            hdd.Identity.Model,
		ConfirmCapacityBytes:    hdd.Identity.CapacityBytes,
		ConfirmSerialOrUniqueID: hdd.Identity.Serial,
		Confirmed:               true,
	}); err == nil {
		t.Fatalf("expected StartWipe to reject MethodNativeSanitize on HDD")
	}
	if opener.Calls() != 0 {
		t.Fatalf("expected 0 opener calls on rejected confirmations/methods, got %d", opener.Calls())
	}

	// Start valid wipe and confirm concurrent StartWipe is rejected.
	validReq := StartWipeRequest{
		DiskNumber:              hdd.DiskNumber,
		Method:                  wipeengine.MethodLevel2,
		ConfirmModel:            hdd.Identity.Model,
		ConfirmCapacityBytes:    hdd.Identity.CapacityBytes,
		ConfirmSerialOrUniqueID: hdd.Identity.Serial,
		Confirmed:               true,
	}
	if err := app.StartWipe(validReq); err != nil {
		t.Fatalf("valid StartWipe failed: %v", err)
	}

	select {
	case <-writeStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for wipe start")
	}

	if err := app.StartWipe(validReq); err == nil {
		t.Fatalf("expected concurrent StartWipe to be rejected")
	}

	// CancelWipe stops the active overwrite cleanly with INCONCLUSIVE outcome.
	if err := app.CancelWipe(); err != nil {
		t.Fatalf("CancelWipe failed: %v", err)
	}
	close(proceedWrite)

	var payload WipeCompletePayload
	select {
	case payload = <-rt.completeCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for cancelled wipe:complete event")
	}

	if payload.Result.Outcome != wipeengine.OutcomeInconclusive {
		t.Fatalf("expected OutcomeInconclusive after CancelWipe, got %+v", payload.Result)
	}
	if payload.Report.Outcome != "INCONCLUSIVE" {
		t.Fatalf("expected INCONCLUSIVE report outcome, got %q", payload.Report.Outcome)
	}
	if !app.CanClose() {
		t.Fatalf("expected CanClose()==true after cancelled wipe finishes")
	}
	if !raw.IsClosed() {
		t.Fatalf("expected raw disk handle to be closed after CancelWipe")
	}
	for i, h := range volAPI.Handles() {
		if !h.IsClosed() {
			t.Fatalf("expected volume lease handle %d to be released after CancelWipe", i)
		}
	}
}

func TestApp_SaveReportWritesFileAndHandlesDialogCancel(t *testing.T) {
	hdd := sampleHDDDrive()
	raw := newFakeRawDisk(4096, 512)
	app, _, _, _, _, rt := newTestFixture(hdd, raw)

	if _, err := app.ScanDrives(); err != nil {
		t.Fatalf("ScanDrives failed: %v", err)
	}
	if err := app.StartWipe(StartWipeRequest{
		DiskNumber:              hdd.DiskNumber,
		Method:                  wipeengine.MethodLevel1,
		ConfirmModel:            hdd.Identity.Model,
		ConfirmCapacityBytes:    hdd.Identity.CapacityBytes,
		ConfirmSerialOrUniqueID: hdd.Identity.Serial,
		Confirmed:               true,
	}); err != nil {
		t.Fatalf("StartWipe failed: %v", err)
	}

	var payload WipeCompletePayload
	select {
	case payload = <-rt.completeCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for wipe:complete")
	}

	// Empty dialog path (user cancelled) returns ("", nil) cleanly.
	rt.savePath = ""
	savedPath, err := app.SaveReport()
	if err != nil || savedPath != "" {
		t.Fatalf("expected (\"\", nil) on cancelled save dialog, got (%q, %v)", savedPath, err)
	}
	if !strings.HasPrefix(rt.lastSaveName, "cleanslate-") || !strings.HasSuffix(rt.lastSaveName, ".txt") {
		t.Fatalf("unexpected default report filename %q", rt.lastSaveName)
	}

	// Non-empty path writes exact PlainText bytes to disk.
	targetFile := filepath.Join(t.TempDir(), "verified-report.txt")
	rt.savePath = targetFile
	savedPath, err = app.SaveReport()
	if err != nil || savedPath != targetFile {
		t.Fatalf("expected (%q, nil), got (%q, %v)", targetFile, savedPath, err)
	}
	got, err := os.ReadFile(targetFile)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if string(got) != payload.Report.PlainText {
		t.Fatalf("saved PlainText mismatch")
	}
}

func TestApp_NativeSanitizeAndJSONContract(t *testing.T) {
	nvme := sampleNVMeDrive()
	raw := newFakeRawDisk(8192, 512)

	sanitizeStarted := make(chan struct{})
	proceedSanitize := make(chan struct{})
	raw.sanitizeHook = func() {
		close(sanitizeStarted)
		<-proceedSanitize
	}

	app, _, _, _, opener, rt := newTestFixture(nvme, raw)
	if _, err := app.ScanDrives(); err != nil {
		t.Fatalf("ScanDrives failed: %v", err)
	}

	// Overwrite methods must be rejected on SSD/NVMe drives.
	if _, err := app.RunSafetyChecks(nvme.DiskNumber, wipeengine.MethodLevel1); err == nil {
		t.Fatalf("expected RunSafetyChecks to reject MethodLevel1 on NVMe")
	}
	if err := app.StartWipe(StartWipeRequest{
		DiskNumber:              nvme.DiskNumber,
		Method:                  wipeengine.MethodLevel1,
		ConfirmModel:            nvme.Identity.Model,
		ConfirmCapacityBytes:    nvme.Identity.CapacityBytes,
		ConfirmSerialOrUniqueID: nvme.Identity.Serial,
		Confirmed:               true,
	}); err == nil {
		t.Fatalf("expected StartWipe to reject MethodLevel1 on NVMe")
	}
	if opener.Calls() != 0 {
		t.Fatalf("expected 0 opener calls on rejected method, got %d", opener.Calls())
	}

	// Unmarshal StartWipeRequest using exact brief JSON tags.
	rawJSON := `{"diskNumber":2,"method":"native_sanitize","confirmModel":"Samsung SSD 990 PRO","confirmCapacityBytes":8192,"confirmSerialOrUniqueId":"S711NX0T12345","confirmed":true}`
	var req StartWipeRequest
	if err := json.Unmarshal([]byte(rawJSON), &req); err != nil {
		t.Fatalf("unmarshal StartWipeRequest failed: %v", err)
	}
	if err := app.StartWipe(req); err != nil {
		t.Fatalf("StartWipe native sanitize failed: %v", err)
	}

	select {
	case <-sanitizeStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for native sanitize start")
	}

	// Firmware sanitize cannot be cancelled once IOCTL is submitted.
	if err := app.CancelWipe(); err == nil {
		t.Fatalf("expected CancelWipe to refuse during native sanitize")
	}
	close(proceedSanitize)

	var payload WipeCompletePayload
	select {
	case payload = <-rt.completeCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for native sanitize wipe:complete")
	}
	if payload.Result.Outcome != wipeengine.OutcomeCompleted {
		t.Fatalf("expected completed native sanitize, got %+v", payload.Result)
	}
	if !raw.IsClosed() {
		t.Fatalf("expected raw handle closed after native sanitize")
	}

	// Verify StartupState / ScanResult / PreFlightResponse / WipeCompletePayload JSON keys.
	stateBytes, err := json.Marshal(app.GetStartupState())
	if err != nil {
		t.Fatalf("marshal StartupState: %v", err)
	}
	for _, key := range []string{`"elevated"`, `"host"`, `"toolVersion"`} {
		if !strings.Contains(string(stateBytes), key) {
			t.Fatalf("StartupState JSON missing %s: %s", key, stateBytes)
		}
	}

	scanRes, err := app.ScanDrives()
	if err != nil {
		t.Fatalf("ScanDrives failed: %v", err)
	}
	scanBytes, err := json.Marshal(scanRes)
	if err != nil {
		t.Fatalf("marshal ScanResult: %v", err)
	}
	for _, key := range []string{`"drives"`, `"globalBlockReason"`, `"mappedVolumeCount"`, `"scannedAt"`} {
		if !strings.Contains(string(scanBytes), key) {
			t.Fatalf("ScanResult JSON missing %s: %s", key, scanBytes)
		}
	}

	preRes, err := app.RunSafetyChecks(nvme.DiskNumber, wipeengine.MethodNativeSanitize)
	if err != nil {
		t.Fatalf("RunSafetyChecks failed: %v", err)
	}
	defer func() { _ = app.CancelPreFlight() }()
	preBytes, err := json.Marshal(preRes)
	if err != nil {
		t.Fatalf("marshal PreFlightResponse: %v", err)
	}
	for _, key := range []string{`"passed"`, `"checks"`, `"drive"`} {
		if !strings.Contains(string(preBytes), key) {
			t.Fatalf("PreFlightResponse JSON missing %s: %s", key, preBytes)
		}
	}

	completeBytes, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal WipeCompletePayload: %v", err)
	}
	for _, key := range []string{`"drive"`, `"result"`, `"report"`} {
		if !strings.Contains(string(completeBytes), key) {
			t.Fatalf("WipeCompletePayload JSON missing %s: %s", key, completeBytes)
		}
	}

	progressEvents := rt.ProgressEvents()
	if len(progressEvents) == 0 || slices.ContainsFunc(progressEvents, func(p wipeengine.WipeProgress) bool { return p.CancelAllowed }) {
		t.Fatalf("expected native sanitize progress events with CancelAllowed=false, got %+v", progressEvents)
	}
}

type nonRawDiskCloser struct {
	mu     sync.Mutex
	closed bool
}

func (c *nonRawDiskCloser) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	return nil
}

func (c *nonRawDiskCloser) IsClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

type customOpener struct {
	handle io.Closer
}

func (o *customOpener) OpenAndVerify(_ context.Context, _ string, _ discovery.StableIdentity) (io.Closer, error) {
	return o.handle, nil
}

func TestApp_PreFlightFailureReturnsChecksAndReleasesNothingLeaked(t *testing.T) {
	hdd := sampleHDDDrive()
	raw := newFakeRawDisk(4096, 512)
	app, _, _, volAPI, _, _ := newTestFixture(hdd, raw)
	if _, err := app.ScanDrives(); err != nil {
		t.Fatalf("ScanDrives failed: %v", err)
	}

	// Make VolumeAPI fail on OpenVolumeRW so Check #5 fails.
	volAPI.openErr = errors.New("volume in use")
	pre, err := app.RunSafetyChecks(hdd.DiskNumber, wipeengine.MethodLevel1)
	if err != nil {
		t.Fatalf("expected PreFlightResponse with Passed=false rather than Go error, got %v", err)
	}
	if pre.Passed {
		t.Fatalf("expected Passed=false when volume lock fails")
	}
	if len(pre.Checks) != 5 || pre.Checks[4].Passed || pre.Error == "" {
		t.Fatalf("expected 5 checks with check #5 failed and Error populated, got %+v", pre)
	}
}

func TestApp_StartWipeCleansUpInvalidRawHandleAndPanicRecovery(t *testing.T) {
	hdd := sampleHDDDrive()
	badCloser := &nonRawDiskCloser{}

	plat := &fakePlatformService{elevated: true, host: supportedHost()}
	prober := &fakeDiskProber{
		drives: []discovery.DriveInfo{hdd},
		probes: map[string]discovery.RawDiskProbe{
			hdd.DevicePath: {
				DiskNumber:         hdd.DiskNumber,
				DevicePath:         hdd.DevicePath,
				Model:              hdd.Identity.Model,
				IOCTLSerial:        hdd.Identity.Serial,
				IOCTLCapacityBytes: hdd.Identity.CapacityBytes,
				LogicalSectorBytes: hdd.LogicalSectorBytes,
				Bus:                hdd.Identity.Bus,
			},
		},
	}
	extents := []systemguard.VolumeExtent{{
		VolumeGUID:  `\\?\Volume{11111111-1111-1111-1111-111111111111}\`,
		MountPoint:  `E:\`,
		DiskNumbers: []uint32{hdd.DiskNumber},
	}}
	topo := &fakeTopologySource{snap: systemguard.TopologySnapshot{VolumeExtents: extents, TotalMappedVolumes: 1}}
	volAPI := &fakeVolumeAPI{extents: extents}
	rt := newFakeRuntimeBridge()

	app := NewApp(Dependencies{
		Platform: plat,
		Prober:   prober,
		Topology: topo,
		Volumes:  volumecontrol.NewManager(volAPI),
		Opener:   &customOpener{handle: badCloser},
		Runtime:  rt,
	})
	if _, err := app.ScanDrives(); err != nil {
		t.Fatalf("ScanDrives failed: %v", err)
	}
	err := app.StartWipe(StartWipeRequest{
		DiskNumber:              hdd.DiskNumber,
		Method:                  wipeengine.MethodLevel1,
		ConfirmModel:            hdd.Identity.Model,
		ConfirmCapacityBytes:    hdd.Identity.CapacityBytes,
		ConfirmSerialOrUniqueID: hdd.Identity.Serial,
		Confirmed:               true,
	})
	if err == nil || !strings.Contains(err.Error(), "RawDisk") {
		t.Fatalf("expected RawDisk type assertion error, got %v", err)
	}
	if !badCloser.IsClosed() {
		t.Fatalf("expected non-RawDisk handle to be closed on cleanup")
	}
	for i, h := range volAPI.Handles() {
		if !h.IsClosed() {
			t.Fatalf("expected volume lease %d to be released on invalid handle cleanup", i)
		}
	}
	if !app.CanClose() {
		t.Fatalf("expected CanClose()==true after invalid handle rejection")
	}

	// Verify panic recovery inside async wipe goroutine cleans up handle/lease and emits OutcomeFailed.
	raw := newFakeRawDisk(4096, 512)
	appPanic := NewApp(Dependencies{
		Platform: plat,
		Prober:   prober,
		Topology: topo,
		Volumes:  volumecontrol.NewManager(volAPI),
		Opener:   &fakeHandleOpener{disk: raw},
		Runtime:  rt,
		RunOverwrite: func(_ context.Context, _ discovery.DriveInfo, _ wipeengine.RawDisk, _ wipeengine.WipeMethod, _ wipeengine.OverwriteOptions, _ func(wipeengine.WipeProgress)) wipeengine.WipeResult {
			panic("simulated runner panic")
		},
	})
	if _, err := appPanic.ScanDrives(); err != nil {
		t.Fatalf("ScanDrives failed: %v", err)
	}
	if err := appPanic.StartWipe(StartWipeRequest{
		DiskNumber:              hdd.DiskNumber,
		Method:                  wipeengine.MethodLevel1,
		ConfirmModel:            hdd.Identity.Model,
		ConfirmCapacityBytes:    hdd.Identity.CapacityBytes,
		ConfirmSerialOrUniqueID: hdd.Identity.Serial,
		Confirmed:               true,
	}); err != nil {
		t.Fatalf("StartWipe failed: %v", err)
	}

	var payload WipeCompletePayload
	select {
	case payload = <-rt.completeCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for panic recovery wipe:complete event")
	}
	if payload.Result.Outcome != wipeengine.OutcomeFailed || payload.Report.Outcome != "FAILED" {
		t.Fatalf("expected FAILED outcome after panic recovery, got result=%+v report=%+v", payload.Result, payload.Report.Outcome)
	}
	if !raw.IsClosed() {
		t.Fatalf("expected raw handle closed on panic recovery")
	}
	for i, h := range volAPI.Handles() {
		if !h.IsClosed() {
			t.Fatalf("expected volume lease %d released on panic recovery", i)
		}
	}
	if !appPanic.CanClose() {
		t.Fatalf("expected CanClose()==true after panic recovery")
	}
}

func TestApp_CancelPreFlightRacesWithStartWipeDuringAuthorizeAndOpen(t *testing.T) {
	hdd := sampleHDDDrive()
	raw := newFakeRawDisk(4096, 512)
	app, plat, _, volAPI, opener, rt := newTestFixture(hdd, raw)

	if _, err := app.ScanDrives(); err != nil {
		t.Fatalf("ScanDrives failed: %v", err)
	}
	pre, err := app.RunSafetyChecks(hdd.DiskNumber, wipeengine.MethodLevel1)
	if err != nil || !pre.Passed {
		t.Fatalf("RunSafetyChecks failed: err=%v pre=%+v", err, pre)
	}
	handles := volAPI.Handles()
	if len(handles) != 1 || handles[0].IsClosed() {
		t.Fatalf("expected 1 open held lease before StartWipe, got %+v", handles)
	}

	enteredOpen := make(chan struct{})
	proceedOpen := make(chan struct{})
	opener.openHook = func(_ int) {
		close(enteredOpen)
		<-proceedOpen
	}

	startErrCh := make(chan error, 1)
	go func() {
		startErrCh <- app.StartWipe(StartWipeRequest{
			DiskNumber:              hdd.DiskNumber,
			Method:                  wipeengine.MethodLevel1,
			ConfirmModel:            hdd.Identity.Model,
			ConfirmCapacityBytes:    hdd.Identity.CapacityBytes,
			ConfirmSerialOrUniqueID: hdd.Identity.Serial,
			Confirmed:               true,
		})
	}()

	select {
	case <-enteredOpen:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for StartWipe to enter OpenAndVerify")
	}

	if app.CanClose() {
		t.Fatalf("expected CanClose()==false during AuthorizeAndOpen")
	}
	if err := app.CancelPreFlight(); err == nil {
		t.Fatalf("expected CancelPreFlight to fail while StartWipe holds wipe slot")
	}
	if _, err := app.ScanDrives(); err == nil {
		t.Fatalf("expected ScanDrives to fail while StartWipe holds wipe slot")
	}
	if _, err := app.RunSafetyChecks(hdd.DiskNumber, wipeengine.MethodLevel1); err == nil {
		t.Fatalf("expected RunSafetyChecks to fail while StartWipe holds wipe slot")
	}
	if err := app.RelaunchElevated(); err == nil || plat.relaunchCnt != 0 {
		t.Fatalf("expected RelaunchElevated to fail without relaunching (err=%v cnt=%d)", err, plat.relaunchCnt)
	}
	app.Quit()
	if rt.quitCalls != 0 {
		t.Fatalf("expected Quit to abort while StartWipe holds wipe slot, got quitCalls=%d", rt.quitCalls)
	}
	if handles[0].IsClosed() {
		t.Fatalf("held VolumeLease was released underneath active StartWipe")
	}

	close(proceedOpen)
	select {
	case err := <-startErrCh:
		if err != nil {
			t.Fatalf("expected StartWipe to succeed, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for StartWipe return")
	}

	var payload WipeCompletePayload
	select {
	case payload = <-rt.completeCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for wipe:complete")
	}
	if payload.Result.Outcome != wipeengine.OutcomeCompleted {
		t.Fatalf("expected OutcomeCompleted, got %+v", payload.Result)
	}
	if !raw.IsClosed() || !handles[0].IsClosed() {
		t.Fatalf("expected raw handle and volume lease closed after wipe completion (raw=%v lease=%v)", raw.IsClosed(), handles[0].IsClosed())
	}
}

func TestApp_ConcurrentPreFlightAndCancelNeverLeaksVolumeLeases(t *testing.T) {
	t.Run("cancel_pre_flight_supersedes_in_flight_run", func(t *testing.T) {
		hdd := sampleHDDDrive()
		raw := newFakeRawDisk(4096, 512)
		app, _, prober, volAPI, _, _ := newTestFixture(hdd, raw)

		if _, err := app.ScanDrives(); err != nil {
			t.Fatalf("ScanDrives failed: %v", err)
		}

		enteredProbe := make(chan struct{})
		proceedProbe := make(chan struct{})
		prober.probeHook = func(call int) {
			if call == 1 {
				close(enteredProbe)
				<-proceedProbe
			}
		}

		type preResult struct {
			resp PreFlightResponse
			err  error
		}
		resCh := make(chan preResult, 1)
		go func() {
			resp, err := app.RunSafetyChecks(hdd.DiskNumber, wipeengine.MethodLevel1)
			resCh <- preResult{resp: resp, err: err}
		}()

		select {
		case <-enteredProbe:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for RunSafetyChecks ProbeDevicePath")
		}

		if err := app.CancelPreFlight(); err != nil {
			t.Fatalf("CancelPreFlight failed: %v", err)
		}
		close(proceedProbe)

		var got preResult
		select {
		case got = <-resCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for superseded RunSafetyChecks")
		}
		if got.err == nil {
			t.Fatalf("expected superseded RunSafetyChecks to return error, got resp=%+v", got.resp)
		}
		handles := volAPI.Handles()
		if len(handles) != 1 {
			t.Fatalf("expected 1 volume handle created by in-flight RunPreFlight, got %d", len(handles))
		}
		if !handles[0].IsClosed() {
			t.Fatalf("expected superseded RunSafetyChecks lease to be released immediately without leaking")
		}
	})

	t.Run("concurrent_run_safety_checks_supersedes_earlier_run", func(t *testing.T) {
		hdd := sampleHDDDrive()
		raw := newFakeRawDisk(4096, 512)
		app, _, prober, volAPI, _, _ := newTestFixture(hdd, raw)

		if _, err := app.ScanDrives(); err != nil {
			t.Fatalf("ScanDrives failed: %v", err)
		}

		enteredProbe1 := make(chan struct{})
		proceedProbe1 := make(chan struct{})
		prober.probeHook = func(call int) {
			if call == 1 { // First RunSafetyChecks call
				close(enteredProbe1)
				<-proceedProbe1
			}
		}

		type preResult struct {
			resp PreFlightResponse
			err  error
		}
		firstCh := make(chan preResult, 1)
		go func() {
			resp, err := app.RunSafetyChecks(hdd.DiskNumber, wipeengine.MethodLevel1)
			firstCh <- preResult{resp: resp, err: err}
		}()

		select {
		case <-enteredProbe1:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for first RunSafetyChecks ProbeDevicePath")
		}

		// Second RunSafetyChecks runs while first is in flight and supersedes it.
		secondResp, secondErr := app.RunSafetyChecks(hdd.DiskNumber, wipeengine.MethodLevel1)
		if secondErr != nil || !secondResp.Passed {
			t.Fatalf("expected winning second RunSafetyChecks to pass, got err=%v resp=%+v", secondErr, secondResp)
		}

		close(proceedProbe1)
		var first preResult
		select {
		case first = <-firstCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for first RunSafetyChecks")
		}
		if first.err == nil {
			t.Fatalf("expected earlier RunSafetyChecks to be rejected as superseded, got resp=%+v", first.resp)
		}

		handles := volAPI.Handles()
		if len(handles) != 2 {
			t.Fatalf("expected 2 volume handles created (winning + superseded), got %d", len(handles))
		}
		openCount := 0
		for _, h := range handles {
			if !h.IsClosed() {
				openCount++
			}
		}
		if openCount != 1 {
			t.Fatalf("expected exactly 1 open volume handle (the winning RunSafetyChecks lease), got %d", openCount)
		}

		if err := app.CancelPreFlight(); err != nil {
			t.Fatalf("CancelPreFlight failed: %v", err)
		}
		for i, h := range handles {
			if !h.IsClosed() {
				t.Fatalf("expected volume handle %d closed after CancelPreFlight", i)
			}
		}
	})
}

func TestApp_ShutdownRacesWithStartWipeDuringAuthorizeAndOpen(t *testing.T) {
	hdd := sampleHDDDrive()
	raw := newFakeRawDisk(4096, 512)
	app, _, _, volAPI, opener, rt := newTestFixture(hdd, raw)

	var wipeRan bool
	var wipeRanMu sync.Mutex
	app.deps.RunOverwrite = func(_ context.Context, _ discovery.DriveInfo, _ wipeengine.RawDisk, _ wipeengine.WipeMethod, _ wipeengine.OverwriteOptions, _ func(wipeengine.WipeProgress)) wipeengine.WipeResult {
		wipeRanMu.Lock()
		wipeRan = true
		wipeRanMu.Unlock()
		return wipeengine.WipeResult{Outcome: wipeengine.OutcomeCompleted}
	}

	if _, err := app.ScanDrives(); err != nil {
		t.Fatalf("ScanDrives failed: %v", err)
	}
	pre, err := app.RunSafetyChecks(hdd.DiskNumber, wipeengine.MethodLevel1)
	if err != nil || !pre.Passed {
		t.Fatalf("RunSafetyChecks failed: err=%v pre=%+v", err, pre)
	}

	enteredOpen := make(chan struct{})
	proceedOpen := make(chan struct{})
	opener.openHook = func(_ int) {
		close(enteredOpen)
		<-proceedOpen
	}

	startErrCh := make(chan error, 1)
	go func() {
		startErrCh <- app.StartWipe(StartWipeRequest{
			DiskNumber:              hdd.DiskNumber,
			Method:                  wipeengine.MethodLevel1,
			ConfirmModel:            hdd.Identity.Model,
			ConfirmCapacityBytes:    hdd.Identity.CapacityBytes,
			ConfirmSerialOrUniqueID: hdd.Identity.Serial,
			Confirmed:               true,
		})
	}()

	select {
	case <-enteredOpen:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for StartWipe to enter OpenAndVerify")
	}

	app.Shutdown(context.Background())
	close(proceedOpen)

	var startErr error
	select {
	case startErr = <-startErrCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for StartWipe to abort on shutdown")
	}
	if startErr == nil || !strings.Contains(strings.ToLower(startErr.Error()), "shutting down") {
		t.Fatalf("expected shutdown abort error from StartWipe, got %v", startErr)
	}

	wipeRanMu.Lock()
	ran := wipeRan
	wipeRanMu.Unlock()
	if ran {
		t.Fatalf("wipe goroutine must NOT spawn when Shutdown raced with AuthorizeAndOpen")
	}
	if !raw.IsClosed() {
		t.Fatalf("expected authorized raw disk handle to be cleaned up on shutdown abort")
	}
	for i, h := range volAPI.Handles() {
		if !h.IsClosed() {
			t.Fatalf("expected volume lease handle %d to be released on shutdown abort", i)
		}
	}
	if !app.CanClose() {
		t.Fatalf("expected CanClose()==true after shutdown abort")
	}
	select {
	case ev := <-rt.completeCh:
		t.Fatalf("expected no wipe:complete event when wipe never started, got %+v", ev)
	default:
	}
}

func TestApp_BeforeCloseEmitsCloseBlockedDuringActiveWipe(t *testing.T) {
	t.Run("hdd_overwrite_emits_cancel_allowed_true", func(t *testing.T) {
		hdd := sampleHDDDrive()
		raw := newFakeRawDisk(4096, 512)
		entered := make(chan struct{})
		proceed := make(chan struct{})
		var once sync.Once
		raw.writeHook = func(_ int64, _ []byte) {
			once.Do(func() {
				close(entered)
				<-proceed
			})
		}

		app, _, _, _, _, rt := newTestFixture(hdd, raw)
		if app.BeforeClose(context.Background()) {
			t.Fatalf("BeforeClose should allow close when idle")
		}
		if len(rt.CloseBlockedEvents()) != 0 {
			t.Fatalf("expected 0 close-blocked events when idle")
		}

		if _, err := app.ScanDrives(); err != nil {
			t.Fatalf("ScanDrives: %v", err)
		}
		if _, err := app.RunSafetyChecks(hdd.DiskNumber, wipeengine.MethodLevel1); err != nil {
			t.Fatalf("RunSafetyChecks: %v", err)
		}
		if err := app.StartWipe(StartWipeRequest{
			DiskNumber:              hdd.DiskNumber,
			Method:                  wipeengine.MethodLevel1,
			ConfirmModel:            hdd.Identity.Model,
			ConfirmCapacityBytes:    hdd.Identity.CapacityBytes,
			ConfirmSerialOrUniqueID: hdd.Identity.Serial,
			Confirmed:               true,
		}); err != nil {
			t.Fatalf("StartWipe: %v", err)
		}

		<-entered
		if !app.BeforeClose(context.Background()) {
			t.Fatalf("BeforeClose must return true (block close) while overwrite wipe is running")
		}
		events := rt.CloseBlockedEvents()
		if len(events) != 1 {
			t.Fatalf("expected 1 wipe:close-blocked event, got %d", len(events))
		}
		if events[0].Method != wipeengine.MethodLevel1 || !events[0].CancelAllowed || events[0].Message == "" {
			t.Fatalf("unexpected close-blocked payload: %+v", events[0])
		}

		close(proceed)
		<-rt.completeCh
		if app.BeforeClose(context.Background()) {
			t.Fatalf("BeforeClose must return false after wipe completes")
		}
	})

	t.Run("native_sanitize_emits_cancel_allowed_false", func(t *testing.T) {
		nvme := sampleNVMeDrive()
		raw := newFakeRawDisk(8192, 512)
		entered := make(chan struct{})
		proceed := make(chan struct{})
		raw.sanitizeHook = func() {
			close(entered)
			<-proceed
		}

		app, _, _, _, _, rt := newTestFixture(nvme, raw)
		if _, err := app.ScanDrives(); err != nil {
			t.Fatalf("ScanDrives: %v", err)
		}
		if _, err := app.RunSafetyChecks(nvme.DiskNumber, wipeengine.MethodNativeSanitize); err != nil {
			t.Fatalf("RunSafetyChecks: %v", err)
		}
		if err := app.StartWipe(StartWipeRequest{
			DiskNumber:              nvme.DiskNumber,
			Method:                  wipeengine.MethodNativeSanitize,
			ConfirmModel:            nvme.Identity.Model,
			ConfirmCapacityBytes:    nvme.Identity.CapacityBytes,
			ConfirmSerialOrUniqueID: nvme.Identity.Serial,
			Confirmed:               true,
		}); err != nil {
			t.Fatalf("StartWipe: %v", err)
		}

		<-entered
		if !app.BeforeClose(context.Background()) {
			t.Fatalf("BeforeClose must return true while native sanitize is running")
		}
		events := rt.CloseBlockedEvents()
		if len(events) != 1 {
			t.Fatalf("expected 1 wipe:close-blocked event, got %d", len(events))
		}
		if events[0].Method != wipeengine.MethodNativeSanitize || events[0].CancelAllowed || events[0].Message == "" {
			t.Fatalf("unexpected sanitize close-blocked payload: %+v", events[0])
		}

		close(proceed)
		<-rt.completeCh
	})
}

func TestApp_RemovableUSBFlashAcceptsLevel1SafetyChecksAndStartWipe(t *testing.T) {
	usbFlash := discovery.DriveInfo{
		DiskNumber:          1,
		DevicePath:          `\\.\PHYSICALDRIVE1`,
		LogicalSectorBytes:  512,
		PhysicalSectorBytes: 512,
		IsUSB:               true,
		IsRemovable:         true,
		Identity: discovery.StableIdentity{
			Model:         "Generic Physical Disk",
			Serial:        "047902743090",
			UniqueID:      `USBSTOR\DISK&VEN_&PROD_&REV_PMAP\0707395F1B7F4924&0:YellowBox`,
			CapacityBytes: 4096,
			Bus:           discovery.BusUSB,
			Media:         discovery.MediaRemovableFlash,
		},
		Volumes: []discovery.VolumeSummary{
			{
				GUID:       `\\?\Volume{11111111-1111-1111-1111-111111111111}\`,
				MountPoint: `E:\`,
				Label:      "THUMB",
				FileSystem: "FAT32",
				SizeBytes:  4096,
			},
		},
		Eligibility: discovery.EligibleOverwrite,
		StatusLabel: "Eligible · overwrite (USB flash)",
	}
	raw := newFakeRawDisk(4096, 512)
	app, _, _, _, _, rt := newTestFixture(usbFlash, raw)

	if _, err := app.ScanDrives(); err != nil {
		t.Fatalf("ScanDrives failed: %v", err)
	}

	// Native sanitize must still be rejected on MediaRemovableFlash.
	if _, err := app.RunSafetyChecks(usbFlash.DiskNumber, wipeengine.MethodNativeSanitize); err == nil {
		t.Fatalf("expected RunSafetyChecks to reject MethodNativeSanitize on MediaRemovableFlash")
	}

	// Both Level 2 and Level 1 overwrite must pass safety checks on MediaRemovableFlash.
	preL2, err := app.RunSafetyChecks(usbFlash.DiskNumber, wipeengine.MethodLevel2)
	if err != nil || !preL2.Passed {
		t.Fatalf("RunSafetyChecks Level2 on MediaRemovableFlash failed: err=%v pre=%+v", err, preL2)
	}
	if err := app.CancelPreFlight(); err != nil {
		t.Fatalf("CancelPreFlight failed: %v", err)
	}

	pre, err := app.RunSafetyChecks(usbFlash.DiskNumber, wipeengine.MethodLevel1)
	if err != nil || !pre.Passed {
		t.Fatalf("RunSafetyChecks Level1 on MediaRemovableFlash failed: err=%v pre=%+v", err, pre)
	}

	if err := app.StartWipe(StartWipeRequest{
		DiskNumber:              usbFlash.DiskNumber,
		Method:                  wipeengine.MethodLevel1,
		ConfirmModel:            usbFlash.Identity.Model,
		ConfirmCapacityBytes:    usbFlash.Identity.CapacityBytes,
		ConfirmSerialOrUniqueID: usbFlash.Identity.DisplaySerial(),
		Confirmed:               true,
	}); err != nil {
		t.Fatalf("StartWipe Level1 on MediaRemovableFlash failed: %v", err)
	}

	var payload WipeCompletePayload
	select {
	case payload = <-rt.completeCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for wipe:complete")
	}
	if payload.Result.Outcome != wipeengine.OutcomeCompleted {
		t.Fatalf("expected completed outcome, got %+v", payload.Result)
	}
	if !strings.Contains(payload.Report.PlainText, "USB, removable / Removable Flash") {
		t.Fatalf("expected Bus / media 'USB, removable / Removable Flash' in report:\n%s", payload.Report.PlainText)
	}
	if !strings.Contains(payload.Report.PlainText, "Removable flash wear leveling, spare blocks, and remapped areas") {
		t.Fatalf("expected removable flash wear-leveling caveat in report:\n%s", payload.Report.PlainText)
	}
}

func TestApp_FastWipeCompletesWithSkippedReadBack(t *testing.T) {
	disk := discovery.DriveInfo{
		DiskNumber:          1,
		DevicePath:          `\\.\PHYSICALDRIVE1`,
		LogicalSectorBytes:  512,
		PhysicalSectorBytes: 512,
		IsUSB:               true,
		IsRemovable:         true,
		Identity: discovery.StableIdentity{
			Model:         "Generic Physical Disk",
			Serial:        "047902743090",
			CapacityBytes: 4096,
			Bus:           discovery.BusUSB,
			Media:         discovery.MediaRemovableFlash,
		},
		Eligibility: discovery.EligibleOverwrite,
		StatusLabel: "Eligible · overwrite (USB flash)",
	}
	raw := newFakeRawDisk(4096, 512)
	app, _, _, _, _, rt := newTestFixture(disk, raw)

	if _, err := app.ScanDrives(); err != nil {
		t.Fatalf("ScanDrives failed: %v", err)
	}
	pf, err := app.RunSafetyChecks(1, wipeengine.MethodFast)
	if err != nil || !pf.Passed {
		t.Fatalf("RunSafetyChecks(MethodFast) = (%+v, %v), want passed", pf, err)
	}
	if err := app.StartWipe(StartWipeRequest{
		DiskNumber:              1,
		Method:                  wipeengine.MethodFast,
		ConfirmModel:            disk.Identity.Model,
		ConfirmCapacityBytes:    disk.Identity.CapacityBytes,
		ConfirmSerialOrUniqueID: disk.Identity.DisplaySerial(),
		Confirmed:               true,
	}); err != nil {
		t.Fatalf("StartWipe(MethodFast) failed: %v", err)
	}

	var payload WipeCompletePayload
	select {
	case payload = <-rt.completeCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for wipe:complete")
	}
	if payload.Result.Outcome != wipeengine.OutcomeCompleted {
		t.Fatalf("Outcome = %q, want completed (err=%q)", payload.Result.Outcome, payload.Result.ErrMessage)
	}
	if !strings.Contains(payload.Report.PlainText, "No read-back verification was performed") {
		t.Fatalf("expected no-read-back disclaimer in report:\n%s", payload.Report.PlainText)
	}
}

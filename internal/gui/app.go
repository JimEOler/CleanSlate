// Package gui provides the Wails v2 backend bridge connecting the Clean Slate
// desktop UI to platform checks, drive discovery, system guard, pre-flight
// volume locking, target authorization, wipe execution, and report generation.
package gui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"cleanslate/internal/discovery"
	"cleanslate/internal/platform"
	"cleanslate/internal/reporting"
	"cleanslate/internal/systemguard"
	"cleanslate/internal/targetguard"
	"cleanslate/internal/volumecontrol"
	"cleanslate/internal/wipeengine"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	// ToolVersion identifies the Clean Slate desktop build in startup state and reports.
	ToolVersion = "Clean Slate 1.0.0"

	// EventWipeProgress is emitted asynchronously while a wipe or sanitize run executes.
	EventWipeProgress = "wipe:progress"

	// EventWipeComplete is emitted once when a wipe or sanitize run reaches a terminal outcome.
	EventWipeComplete = "wipe:complete"

	// EventWipeCloseBlocked is emitted when window close is blocked while a wipe is active.
	EventWipeCloseBlocked = "wipe:close-blocked"
)

// RuntimeBridge abstracts Wails runtime interactions so App can be unit-tested
// without a live desktop WebView window.
type RuntimeBridge interface {
	Emit(event string, data any)
	SaveFileDialog(defaultFilename string) (string, error)
	ClipboardSetText(text string) error
	Quit()
}

// StartupState describes host elevation, OS compatibility, and tool metadata for Screen 1a.
type StartupState struct {
	Elevated    bool                `json:"elevated"`
	Host        platform.HostStatus `json:"host"`
	ToolVersion string              `json:"toolVersion"`
}

// ScanResult holds evaluated physical drives and host volume topology metadata for Screens 1b–1d.
type ScanResult struct {
	Drives            []discovery.DriveInfo `json:"drives"`
	GlobalBlockReason string                `json:"globalBlockReason"`
	MappedVolumeCount int                   `json:"mappedVolumeCount"`
	ScannedAt         string                `json:"scannedAt"`
}

// PreFlightResponse reports the 5-step pre-flight verification results for Screen 1f.
type PreFlightResponse struct {
	Passed bool                    `json:"passed"`
	Checks []targetguard.CheckItem `json:"checks"`
	Drive  discovery.DriveInfo     `json:"drive"`
	Error  string                  `json:"error,omitempty"`
}

// StartWipeRequest captures the operator's selected disk, method, and explicit hardware confirmation.
type StartWipeRequest struct {
	DiskNumber              uint32                `json:"diskNumber"`
	Method                  wipeengine.WipeMethod `json:"method"`
	ConfirmModel            string                `json:"confirmModel"`
	ConfirmCapacityBytes    uint64                `json:"confirmCapacityBytes"`
	ConfirmSerialOrUniqueID string                `json:"confirmSerialOrUniqueId"`
	Confirmed               bool                  `json:"confirmed"`
}

// WipeCompletePayload delivers the authoritative terminal result and generated report on wipe completion.
type WipeCompletePayload struct {
	Drive  discovery.DriveInfo   `json:"drive"`
	Result wipeengine.WipeResult `json:"result"`
	Report reporting.WipeReport  `json:"report"`
}

// WipeCloseBlockedPayload describes why window termination was refused during an active wipe.
type WipeCloseBlockedPayload struct {
	Method        wipeengine.WipeMethod `json:"method"`
	CancelAllowed bool                  `json:"cancelAllowed"`
	Message       string                `json:"message"`
}

// OverwriteRunner executes an overwrite wipe against a verified RawDisk handle.
type OverwriteRunner func(
	ctx context.Context,
	drive discovery.DriveInfo,
	disk wipeengine.RawDisk,
	method wipeengine.WipeMethod,
	opts wipeengine.OverwriteOptions,
	onProgress func(wipeengine.WipeProgress),
) wipeengine.WipeResult

// SanitizeRunner executes device-native sanitize against a verified RawDisk handle.
type SanitizeRunner func(
	ctx context.Context,
	drive discovery.DriveInfo,
	disk wipeengine.RawDisk,
	onProgress func(wipeengine.WipeProgress),
) wipeengine.WipeResult

// Dependencies supplies all backend services and optional test hooks for App.
type Dependencies struct {
	Platform      platform.Service
	Prober        discovery.DiskProber
	Topology      systemguard.TopologySource
	Volumes       *volumecontrol.Manager
	Opener        targetguard.HandleOpener
	Authorizer    *targetguard.Authorizer
	Runtime       RuntimeBridge
	Now           func() time.Time
	OverwriteOpts wipeengine.OverwriteOptions
	RunOverwrite  OverwriteRunner
	RunSanitize   SanitizeRunner
	ToolVersion   string
}

// App exposes Clean Slate's Wails-bound desktop backend methods and manages
// pre-flight volume leases and wipe execution lifecycle safely.
type App struct {
	deps        Dependencies
	toolVersion string

	mu              sync.Mutex
	ctx             context.Context
	hasScanned      bool
	lastDrives      []discovery.DriveInfo
	heldLease       *volumecontrol.VolumeLease
	preFlightDrive  *discovery.DriveInfo
	preFlightMethod wipeengine.WipeMethod
	preFlightGen    uint64
	shuttingDown    bool
	wipeRunning     bool
	activeMethod    wipeengine.WipeMethod
	wipeCancel      context.CancelFunc
	lastResult      *WipeCompletePayload
}

// NewApp constructs an App from explicit dependencies, filling default runners and clock if omitted.
func NewApp(deps Dependencies) *App {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.RunOverwrite == nil {
		deps.RunOverwrite = wipeengine.RunOverwrite
	}
	if deps.RunSanitize == nil {
		deps.RunSanitize = wipeengine.RunNativeSanitize
	}
	if strings.TrimSpace(deps.ToolVersion) == "" {
		deps.ToolVersion = ToolVersion
	}
	if deps.Authorizer == nil && deps.Prober != nil && deps.Topology != nil && deps.Volumes != nil && deps.Opener != nil {
		deps.Authorizer = targetguard.NewAuthorizer(deps.Prober, deps.Topology, deps.Volumes, deps.Opener)
	}

	app := &App{
		deps:        deps,
		toolVersion: deps.ToolVersion,
	}
	if app.deps.Runtime == nil {
		app.deps.Runtime = &wailsRuntimeBridge{app: app}
	}
	return app
}

// NewDefaultApp constructs an App wired with live Windows platform, discovery,
// systemguard, volumecontrol, and raw disk handle implementations.
func NewDefaultApp() *App {
	return NewApp(Dependencies{
		Platform:    platform.NewWindowsService(),
		Prober:      discovery.NewWindowsProber(),
		Topology:    systemguard.NewWindowsTopologySource(),
		Volumes:     volumecontrol.NewWindowsManager(),
		Opener:      rawDiskOpener{},
		ToolVersion: ToolVersion,
	})
}

// Startup records the Wails application context when the desktop window initializes.
func (a *App) Startup(ctx context.Context) {
	a.mu.Lock()
	a.ctx = ctx
	a.mu.Unlock()
}

// BeforeClose prevents window termination (returns true) while a wipe is in progress,
// emitting EventWipeCloseBlocked so the UI can surface inline guidance.
func (a *App) BeforeClose(_ context.Context) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	running := a.wipeRunning
	method := a.activeMethod
	a.mu.Unlock()
	if !running {
		return false
	}

	cancelAllowed := method != wipeengine.MethodNativeSanitize
	msg := "Close blocked while a wipe is running. Cancel the wipe first or wait for completion."
	if !cancelAllowed {
		msg = "Device-native sanitize cannot be interrupted or closed once submitted to drive firmware. Wait for firmware completion."
	}
	a.runtime().Emit(EventWipeCloseBlocked, WipeCloseBlockedPayload{
		Method:        method,
		CancelAllowed: cancelAllowed,
		Message:       msg,
	})
	return true
}

// Shutdown cancels any active wipe context and immediately releases any held VolumeLease.
func (a *App) Shutdown(_ context.Context) {
	a.mu.Lock()
	a.shuttingDown = true
	a.preFlightGen++
	cancel := a.wipeCancel
	lease := a.heldLease
	a.heldLease = nil
	a.preFlightDrive = nil
	a.preFlightMethod = ""
	a.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if lease != nil {
		_ = lease.Release()
	}
}

// GetStartupState reports elevation state, host OS/CPU status, and tool version.
func (a *App) GetStartupState() StartupState {
	if a == nil || a.deps.Platform == nil {
		return StartupState{
			Elevated:    false,
			ToolVersion: ToolVersion,
		}
	}
	elevated, err := a.deps.Platform.IsElevated()
	return StartupState{
		Elevated:    err == nil && elevated,
		Host:        a.deps.Platform.HostInfo(),
		ToolVersion: a.toolVersion,
	}
}

// RelaunchElevated launches a new elevated Clean Slate instance via UAC and quits this instance.
func (a *App) RelaunchElevated() error {
	a.mu.Lock()
	if a.shuttingDown {
		a.mu.Unlock()
		return errors.New("application is shutting down")
	}
	if a.wipeRunning {
		a.mu.Unlock()
		return errors.New("cannot restart elevated while a wipe is in progress")
	}
	a.mu.Unlock()

	if a.deps.Platform == nil {
		return errors.New("platform service is not configured")
	}
	if err := a.deps.Platform.RelaunchElevated(); err != nil {
		return err
	}
	if _, err := a.releaseHeldLeaseIfIdle(); err != nil {
		return err
	}
	a.runtime().Quit()
	return nil
}

// Quit releases any held pre-flight lease and exits the application when closing is allowed.
func (a *App) Quit() {
	if a == nil {
		return
	}
	if _, err := a.releaseHeldLeaseIfIdle(); err != nil {
		return
	}
	a.runtime().Quit()
}

// CanClose reports whether the window can safely close (false while a wipe is active).
func (a *App) CanClose() bool {
	if a == nil {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.wipeRunning
}

// ScanDrives enumerates physical drives and applies fail-closed systemguard evaluation.
func (a *App) ScanDrives() (ScanResult, error) {
	if _, err := a.checkEnvironmentGate(); err != nil {
		return ScanResult{}, err
	}

	if _, err := a.releaseHeldLeaseIfIdle(); err != nil {
		return ScanResult{}, err
	}

	res, err := a.scanAndEvaluate(a.baseContext())
	if err != nil {
		return ScanResult{}, err
	}
	return res, nil
}

// RunSafetyChecks runs the 5 targetguard pre-flight checks for Screen 1f and holds
// the resulting VolumeLease until CancelPreFlight, StartWipe, ScanDrives, or Shutdown.
func (a *App) RunSafetyChecks(diskNumber uint32, method wipeengine.WipeMethod) (PreFlightResponse, error) {
	if _, err := a.checkEnvironmentGate(); err != nil {
		return PreFlightResponse{}, err
	}

	myGen, err := a.releaseHeldLeaseIfIdle()
	if err != nil {
		return PreFlightResponse{}, err
	}

	auth := a.authorizer()
	if auth == nil {
		return PreFlightResponse{}, errors.New("target authorizer is not configured")
	}

	ctx := a.baseContext()
	selected, err := a.resolveDriveForChecks(ctx, diskNumber)
	if err != nil {
		return PreFlightResponse{
			Passed: false,
			Checks: []targetguard.CheckItem{},
			Error:  err.Error(),
		}, err
	}

	if err := validateMethodForDrive(selected, method); err != nil {
		return PreFlightResponse{
			Passed: false,
			Checks: []targetguard.CheckItem{},
			Drive:  selected,
			Error:  err.Error(),
		}, err
	}

	res, err := auth.RunPreFlight(ctx, selected)
	if err != nil {
		return PreFlightResponse{
			Passed: false,
			Checks: []targetguard.CheckItem{},
			Drive:  selected,
			Error:  err.Error(),
		}, err
	}

	checks := res.Checks
	if checks == nil {
		checks = []targetguard.CheckItem{}
	}
	drive := res.ResolvedDrive
	if drive.Identity.CapacityBytes == 0 && strings.TrimSpace(drive.DevicePath) == "" {
		drive = selected
	}

	if !res.Passed {
		if res.Lease != nil {
			_ = res.Lease.Release()
		}
		return PreFlightResponse{
			Passed: false,
			Checks: checks,
			Drive:  drive,
			Error:  firstFailedCheckError(checks),
		}, nil
	}

	a.mu.Lock()
	if a.wipeRunning || a.shuttingDown || a.preFlightGen != myGen {
		wipeActive := a.wipeRunning
		a.mu.Unlock()
		if res.Lease != nil {
			_ = res.Lease.Release()
		}
		if wipeActive {
			return PreFlightResponse{}, errors.New("a wipe operation started concurrently")
		}
		return PreFlightResponse{}, errors.New("pre-flight safety checks were cancelled or superseded")
	}
	staleLease := a.heldLease
	driveCopy := drive
	a.heldLease = res.Lease
	a.preFlightDrive = &driveCopy
	a.preFlightMethod = method
	a.mu.Unlock()

	if staleLease != nil && staleLease != res.Lease {
		_ = staleLease.Release()
	}

	return PreFlightResponse{
		Passed: true,
		Checks: checks,
		Drive:  drive,
	}, nil
}

// CancelPreFlight immediately releases any VolumeLease held from RunSafetyChecks.
func (a *App) CancelPreFlight() error {
	_, err := a.releaseHeldLeaseIfIdle()
	return err
}

// StartWipe independently re-verifies confirmation, topology protection, volume locks,
// and raw handle identity synchronously, then launches the wipe asynchronously.
func (a *App) StartWipe(req StartWipeRequest) error {
	hostStatus, err := a.checkEnvironmentGate()
	if err != nil {
		return err
	}

	a.mu.Lock()
	if a.shuttingDown {
		a.mu.Unlock()
		return errors.New("application is shutting down")
	}
	if a.wipeRunning {
		a.mu.Unlock()
		return errors.New("a wipe operation is already in progress")
	}
	selected, found := a.lookupSelectedDriveLocked(req.DiskNumber)
	if !found {
		a.mu.Unlock()
		return fmt.Errorf("drive %d was not found in scanned drives; scan drives before wiping", req.DiskNumber)
	}
	if err := validateMethodForDrive(selected, req.Method); err != nil {
		a.mu.Unlock()
		return err
	}
	auth := a.authorizer()
	if auth == nil {
		a.mu.Unlock()
		return errors.New("target authorizer is not configured")
	}
	a.preFlightGen++
	myGen := a.preFlightGen
	existingLease := a.heldLease
	a.heldLease = nil
	a.wipeRunning = true
	a.activeMethod = req.Method
	a.mu.Unlock()

	abortStart := func(cause error) error {
		var toRelease *volumecontrol.VolumeLease
		a.mu.Lock()
		a.wipeRunning = false
		a.activeMethod = ""
		a.wipeCancel = nil
		if existingLease != nil && !existingLease.IsReleased() {
			if !a.shuttingDown && a.preFlightGen == myGen && a.heldLease == nil {
				a.heldLease = existingLease
			} else {
				a.preFlightDrive = nil
				a.preFlightMethod = ""
				toRelease = existingLease
			}
		} else {
			a.preFlightDrive = nil
			a.preFlightMethod = ""
		}
		a.mu.Unlock()
		if toRelease != nil {
			_ = toRelease.Release()
		}
		return cause
	}

	confirm := targetguard.Confirmation{
		Model:            req.ConfirmModel,
		CapacityBytes:    req.ConfirmCapacityBytes,
		SerialOrUniqueID: req.ConfirmSerialOrUniqueID,
		Confirmed:        req.Confirmed,
	}

	authCtx := a.baseContext()
	if req.Method == wipeengine.MethodFast {
		authCtx = wipeengine.WithWriteThroughDisabled(authCtx)
	}
	target, err := auth.AuthorizeAndOpen(authCtx, selected, confirm, existingLease)
	if err != nil {
		return abortStart(err)
	}

	rawDisk, ok := target.RawHandle.(wipeengine.RawDisk)
	if !ok || rawDisk == nil {
		_ = target.Cleanup()
		return abortStart(errors.New("authorized target handle does not implement wipeengine.RawDisk"))
	}

	a.mu.Lock()
	if a.shuttingDown {
		a.wipeRunning = false
		a.activeMethod = ""
		a.wipeCancel = nil
		a.preFlightDrive = nil
		a.preFlightMethod = ""
		a.mu.Unlock()
		_ = target.Cleanup()
		return errors.New("application is shutting down; wipe aborted before start")
	}
	wipeCtx, cancel := context.WithCancel(a.baseContextLocked())
	a.preFlightDrive = nil
	a.preFlightMethod = ""
	a.wipeCancel = cancel
	a.mu.Unlock()

	overwriteOpts := a.deps.OverwriteOpts
	if overwriteOpts.Now == nil {
		overwriteOpts.Now = a.now
	}
	startedFallback := a.now()

	go func() {
		var res wipeengine.WipeResult
		completedNormally := false

		defer func() {
			if r := recover(); r != nil {
				res = wipeengine.WipeResult{
					Method:            req.Method,
					Outcome:           wipeengine.OutcomeFailed,
					Headline:          "Wipe aborted by unexpected internal panic",
					Summary:           fmt.Sprintf("Unexpected internal panic: %v", r),
					StartedAt:         startedFallback,
					EndedAt:           a.now(),
					ErrMessage:        fmt.Sprintf("internal panic: %v", r),
					VerificationScope: "Operation aborted due to unexpected internal error.",
				}
			}

			if cleanupErr := target.Cleanup(); cleanupErr != nil && !completedNormally && res.ErrMessage == "" {
				res.ErrMessage = cleanupErr.Error()
			}

			reportTime := res.EndedAt
			if reportTime.IsZero() {
				reportTime = a.now()
			}
			report := reporting.BuildReport(target.Drive, res, hostStatus, a.toolVersion, reportTime)
			payload := WipeCompletePayload{
				Drive:  target.Drive,
				Result: res,
				Report: report,
			}

			a.mu.Lock()
			payloadCopy := payload
			a.lastResult = &payloadCopy
			a.wipeRunning = false
			a.activeMethod = ""
			a.wipeCancel = nil
			a.mu.Unlock()

			cancel()
			a.runtime().Emit(EventWipeComplete, payload)
		}()

		onProgress := func(p wipeengine.WipeProgress) {
			a.runtime().Emit(EventWipeProgress, p)
		}

		if req.Method == wipeengine.MethodNativeSanitize {
			res = a.deps.RunSanitize(wipeCtx, target.Drive, rawDisk, onProgress)
		} else {
			res = a.deps.RunOverwrite(wipeCtx, target.Drive, rawDisk, req.Method, overwriteOpts, onProgress)
		}
		completedNormally = true
	}()

	return nil
}

// CancelWipe requests cancellation of an active overwrite run. Device-native
// sanitize cannot be safely cancelled once submitted to drive firmware.
func (a *App) CancelWipe() error {
	a.mu.Lock()
	if !a.wipeRunning || a.wipeCancel == nil {
		a.mu.Unlock()
		return errors.New("no wipe operation is currently running")
	}
	if a.activeMethod == wipeengine.MethodNativeSanitize {
		a.mu.Unlock()
		return errors.New("device-native sanitize cannot be cancelled once submitted to firmware")
	}
	cancel := a.wipeCancel
	a.mu.Unlock()

	cancel()
	return nil
}

// GetLastResult returns the most recent completed, failed, or inconclusive wipe payload.
func (a *App) GetLastResult() (*WipeCompletePayload, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lastResult == nil {
		return nil, errors.New("no wipe result is available")
	}
	copyPayload := *a.lastResult
	return &copyPayload, nil
}

// CopyReport copies the most recent plain-text wipe report to the Windows clipboard.
func (a *App) CopyReport() error {
	a.mu.Lock()
	if a.lastResult == nil {
		a.mu.Unlock()
		return errors.New("no wipe report is available to copy")
	}
	text := a.lastResult.Report.PlainText
	a.mu.Unlock()

	return a.runtime().ClipboardSetText(text)
}

// SaveReport prompts for a destination file path and writes the most recent plain-text
// wipe report. Cancelling the dialog returns ("", nil).
func (a *App) SaveReport() (string, error) {
	a.mu.Lock()
	if a.lastResult == nil {
		a.mu.Unlock()
		return "", errors.New("no wipe report is available to save")
	}
	filename := strings.TrimSpace(a.lastResult.Report.Filename)
	if filename == "" {
		filename = reporting.DefaultFilename(a.now())
	}
	text := a.lastResult.Report.PlainText
	a.mu.Unlock()

	path, err := a.runtime().SaveFileDialog(filename)
	if err != nil {
		return "", fmt.Errorf("open save report dialog: %w", err)
	}
	if strings.TrimSpace(path) == "" {
		return "", nil
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return "", fmt.Errorf("write wipe report %q: %w", path, err)
	}
	return path, nil
}

func (a *App) checkEnvironmentGate() (platform.HostStatus, error) {
	if a == nil || a.deps.Platform == nil {
		return platform.HostStatus{}, errors.New("platform service is not configured")
	}
	host := a.deps.Platform.HostInfo()
	if !host.SupportedOS {
		reason := strings.TrimSpace(host.BlockReason)
		if reason == "" {
			reason = "Unsupported host operating system or architecture."
		}
		return host, errors.New(reason)
	}
	elevated, err := a.deps.Platform.IsElevated()
	if err != nil {
		return host, fmt.Errorf("check administrator privileges: %w", err)
	}
	if !elevated {
		return host, errors.New("administrator privileges are required; restart Clean Slate as Administrator")
	}
	return host, nil
}

func (a *App) scanAndEvaluate(ctx context.Context) (ScanResult, error) {
	if a.deps.Prober == nil || a.deps.Topology == nil {
		return ScanResult{}, errors.New("drive discovery and topology services are not configured")
	}
	drives, err := a.deps.Prober.Enumerate(ctx)
	if err != nil {
		return ScanResult{}, fmt.Errorf("enumerate physical drives: %w", err)
	}
	topoSnap, err := a.deps.Topology.Snapshot(ctx)
	if err != nil {
		return ScanResult{}, fmt.Errorf("snapshot host topology: %w", err)
	}

	guardRes := systemguard.Evaluate(drives, topoSnap)
	evaluated := guardRes.Drives
	if evaluated == nil {
		evaluated = []discovery.DriveInfo{}
	}

	stored := make([]discovery.DriveInfo, len(evaluated))
	copy(stored, evaluated)

	a.mu.Lock()
	if a.shuttingDown {
		a.mu.Unlock()
		return ScanResult{}, errors.New("application is shutting down")
	}
	if a.wipeRunning {
		a.mu.Unlock()
		return ScanResult{}, errors.New("cannot scan drives while a wipe is in progress")
	}
	a.hasScanned = true
	a.lastDrives = stored
	a.mu.Unlock()

	return ScanResult{
		Drives:            evaluated,
		GlobalBlockReason: guardRes.GlobalBlockReason,
		MappedVolumeCount: guardRes.MappedVolumeCount,
		ScannedAt:         a.now().Format("15:04:05"),
	}, nil
}

func (a *App) resolveDriveForChecks(ctx context.Context, diskNumber uint32) (discovery.DriveInfo, error) {
	a.mu.Lock()
	hasScanned := a.hasScanned
	for _, d := range a.lastDrives {
		if d.DiskNumber == diskNumber {
			a.mu.Unlock()
			return d, nil
		}
	}
	a.mu.Unlock()

	if !hasScanned {
		scanRes, err := a.scanAndEvaluate(ctx)
		if err != nil {
			return discovery.DriveInfo{}, err
		}
		for _, d := range scanRes.Drives {
			if d.DiskNumber == diskNumber {
				return d, nil
			}
		}
	}
	return discovery.DriveInfo{}, fmt.Errorf("drive %d was not found in scanned drives", diskNumber)
}

func (a *App) lookupSelectedDriveLocked(diskNumber uint32) (discovery.DriveInfo, bool) {
	if a.preFlightDrive != nil && a.preFlightDrive.DiskNumber == diskNumber {
		return *a.preFlightDrive, true
	}
	for _, d := range a.lastDrives {
		if d.DiskNumber == diskNumber {
			return d, true
		}
	}
	return discovery.DriveInfo{}, false
}

func (a *App) releaseHeldLeaseIfIdle() (uint64, error) {
	a.mu.Lock()
	if a.shuttingDown {
		a.mu.Unlock()
		return 0, errors.New("application is shutting down")
	}
	if a.wipeRunning {
		a.mu.Unlock()
		return 0, errors.New("cannot perform operation while a wipe is in progress")
	}
	a.preFlightGen++
	gen := a.preFlightGen
	lease := a.heldLease
	a.heldLease = nil
	a.preFlightDrive = nil
	a.preFlightMethod = ""
	a.mu.Unlock()

	if lease != nil {
		if err := lease.Release(); err != nil {
			return gen, err
		}
	}
	return gen, nil
}

func (a *App) authorizer() *targetguard.Authorizer {
	return a.deps.Authorizer
}

func (a *App) baseContext() context.Context {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.baseContextLocked()
}

func (a *App) baseContextLocked() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}

func (a *App) now() time.Time {
	if a != nil && a.deps.Now != nil {
		return a.deps.Now()
	}
	return time.Now()
}

func (a *App) runtime() RuntimeBridge {
	if a != nil && a.deps.Runtime != nil {
		return a.deps.Runtime
	}
	return &wailsRuntimeBridge{app: a}
}

func validateMethodForDrive(drive discovery.DriveInfo, method wipeengine.WipeMethod) error {
	switch method {
	case wipeengine.MethodFast, wipeengine.MethodLevel1, wipeengine.MethodLevel2:
		if drive.Eligibility != discovery.EligibleOverwrite {
			return fmt.Errorf("overwrite method %q is not permitted for drive %d (%s)", method, drive.DiskNumber, drive.Eligibility)
		}
		if drive.Identity.Media != discovery.MediaHDD && drive.Identity.Media != discovery.MediaRemovableFlash {
			return fmt.Errorf("overwrite method %q is only permitted for HDD or removable USB flash media (got %q)", method, drive.Identity.Media)
		}
		return nil
	case wipeengine.MethodNativeSanitize:
		if drive.Eligibility != discovery.EligibleNativeSanitize {
			return fmt.Errorf("device-native sanitize is not permitted for drive %d (%s)", drive.DiskNumber, drive.Eligibility)
		}
		if !drive.NativeSanitizeSupported {
			return fmt.Errorf("drive %d does not report device-native sanitize support", drive.DiskNumber)
		}
		if drive.Identity.Media != discovery.MediaSSD && drive.Identity.Media != discovery.MediaNVMe {
			return fmt.Errorf("device-native sanitize is only permitted for SSD or NVMe media (got %q)", drive.Identity.Media)
		}
		return nil
	default:
		return fmt.Errorf("unsupported wipe method %q", method)
	}
}

func firstFailedCheckError(checks []targetguard.CheckItem) string {
	for _, c := range checks {
		if !c.Passed && strings.TrimSpace(c.Error) != "" {
			return c.Error
		}
	}
	return "pre-flight safety checks failed"
}

type rawDiskOpener struct{}

func (rawDiskOpener) OpenAndVerify(ctx context.Context, devicePath string, expected discovery.StableIdentity) (io.Closer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	disk, err := wipeengine.OpenRawDiskWindowsWithOptions(devicePath, expected, !wipeengine.WriteThroughDisabled(ctx))
	if err != nil {
		if disk != nil {
			_ = disk.Close()
		}
		return nil, err
	}
	if disk == nil {
		return nil, errors.New("raw disk opener returned nil handle")
	}
	return disk, nil
}

type wailsRuntimeBridge struct {
	app *App
}

func (b *wailsRuntimeBridge) runtimeCtx() context.Context {
	if b == nil || b.app == nil {
		return nil
	}
	b.app.mu.Lock()
	ctx := b.app.ctx
	b.app.mu.Unlock()
	return ctx
}

func (b *wailsRuntimeBridge) Emit(event string, data any) {
	ctx := b.runtimeCtx()
	if ctx == nil {
		return
	}
	wailsruntime.EventsEmit(ctx, event, data)
}

func (b *wailsRuntimeBridge) SaveFileDialog(defaultFilename string) (string, error) {
	ctx := b.runtimeCtx()
	if ctx == nil {
		return "", errors.New("application runtime context is not initialized")
	}
	return wailsruntime.SaveFileDialog(ctx, wailsruntime.SaveDialogOptions{
		Title:           "Save Clean Slate Wipe Report",
		DefaultFilename: defaultFilename,
		Filters: []wailsruntime.FileFilter{
			{DisplayName: "Text Files (*.txt)", Pattern: "*.txt"},
		},
	})
}

func (b *wailsRuntimeBridge) ClipboardSetText(text string) error {
	ctx := b.runtimeCtx()
	if ctx == nil {
		return errors.New("application runtime context is not initialized")
	}
	return wailsruntime.ClipboardSetText(ctx, text)
}

func (b *wailsRuntimeBridge) Quit() {
	ctx := b.runtimeCtx()
	if ctx == nil {
		return
	}
	wailsruntime.Quit(ctx)
}

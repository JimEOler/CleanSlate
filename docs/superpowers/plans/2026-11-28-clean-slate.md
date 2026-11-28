# Clean Slate Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build **Clean Slate** (`cleanslate.exe`), a standalone pure-Go Windows 11 desktop application for safely erasing internal and USB-connected physical drives with fail-closed system protection, full read-back HDD overwrite, Windows API SSD/NVMe sanitization, and auditable plain-text reports.

**Architecture:** A pure-Go (`CGO_ENABLED=0`) Wails v2 desktop app in `C:\code\Clean Slate\cleanslate\` embedding a static vanilla HTML/CSS/JS Stratix UI (zero Node/bundler step) over Windows 11's inbox WebView2 runtime. The storage engine is split into seven testable packages (`platform`, `discovery`, `systemguard`, `volumecontrol`, `targetguard`, `wipeengine`, `reporting`) plus `gui` behind narrow OS interfaces so every safety, alignment, mismatch, and failure path is unit-tested without touching real disks.

**Tech Stack:** Go `1.27.4` (`windows/amd64`, `CGO_ENABLED=0`), `github.com/wailsapp/wails/v2`, `golang.org/x/sys/windows`, `github.com/go-ole/go-ole` (pure-Go WMI/COM), Windows Storage/Volume/Disk IOCTLs, embedded Stratix CSS + local Ubuntu / Ubuntu Mono `.ttf` fonts + vanilla ES modules.

**Spec:** `C:\code\Clean Slate\docs\superpowers\specs\2026-11-28-clean-slate-design.md`

---

## Global Constraints

- **Platform:** Windows 11 x64 (build `>= 22000`) on AMD processors; hard-block Windows `< 11`, warn prominently on non-AMD x64 Windows 11.
- **Build & packaging:** Single compiled `.exe` (`cleanslate.exe`), `CGO_ENABLED=0`, zero `gcc`, zero Node/npm/Bun/Svelte/Vite build toolchain; `asInvoker` manifest so non-elevated launch shows Screen `1a`.
- **Branding & offline assets:** Window title `Clean Slate`, report filename `cleanslate-YYYYMMDD-HHMMSS.txt`, Stratix Design System tokens (`#00A9E0`, `#6CC24A`, `#3D5567`, `#2A3B48`, `#E35205`, `#FFB81C`, `#FFFFFF`, `#F1F3F5`), local embedded `Ubuntu` & `Ubuntu Mono` `.ttf` fonts, inline SVG icons, zero external CDN/network calls, zero emoji.
- **Safety invariants:** Fail closed on any incomplete/ambiguous volume-to-disk mapping; protect **only the running Windows host's active** OS/boot/EFI/WinRE/pagefile/hibernation/crash-dump disks plus multi-disk/spanned/Storage Spaces/dynamic/RAID/unresolved disks; block `Unknown`/`SCM` media and drives lacking stable identity; enforce authorization independently in `targetguard` (not UI-only).
- **Wipe & reporting honesty:** Level 1 = `0x00`, Level 2 = `0x00` → `0xFF` → incremental `crypto/rand`, 1 MiB page-aligned unbuffered write-through I/O (`FILE_FLAG_NO_BUFFERING | FILE_FLAG_WRITE_THROUGH`) with per-chunk `FlushFileBuffers` and full byte-for-byte read-back; SSD/NVMe uses `IOCTL_STORAGE_REINITIALIZE_MEDIA` (NVMe `SANICAP`: `BlockErase` → `CryptoErase` → `Default`, `TimeoutInSeconds=3600`, `DisallowUnrestrictedSanitizeExit=false`; SATA SSD Word 59 bit 12: `NULL` input buffer) with **zero silent fallback** to overwrite; outcomes strictly `Completed`, `Failed`, or `Inconclusive`; never claim DoD/NIST certification or verification of remapped/HPA areas.
- **Test safety:** Never run destructive automated tests against real physical drives; all `go test ./...` tests operate on in-memory/mock interfaces.

---

## Review Focus

1. **Stale `PHYSICALDRIVE<n>` index swap between selection and `Wipe Drive`:** Another drive takes the same disk index after reconnect; `targetguard` must detect identity/capacity drift and abort before opening/writing (pinned in Task 4).
2. **Drive capacity not evenly divisible by 1 MiB (sector-aligned tail chunk) or misaligned length:** Final chunk `< 1 MiB` must be written, flushed, and read back accurately without overrun, while non-sector-multiple sizes must fail closed before writing (pinned in Task 5).
3. **USB SSD / flash drive reporting `MSFT_PhysicalDisk.MediaType == 0` with `IncursSeekPenalty == true`:** Must stay `MediaUnknown` and `Blocked` unless ATA Identify Word 217 explicitly reports rotational RPM (`0x0401`–`0xFFFE`) or non-rotating (`0x0001`) (pinned in Task 2).
4. **Partial volume lock failure or Back navigation from `1f`:** Failing to lock volume 2 of 2 must immediately release volume 1's lock; clicking `Back` or closing `1f` must release held locks without leaking handles (pinned in Task 4 & Task 7).
5. **Whitespace-only serial vs. retired foreign Windows drive:** Drives with empty/whitespace serial AND empty UniqueID must be blocked, whereas a retired Windows drive from another PC with valid identity and non-active EFI/Recovery partitions must remain eligible with foreign OS partitions flagged for Confirm warnings (pinned in Task 2 & Task 3).

---

## File Structure

```text
C:\code\Clean Slate\cleanslate\
├── go.mod / go.sum
├── .gitignore
├── wails.json
├── main.go                                 # Wails v2 entry + //go:embed all:frontend (//go:build !test)
├── winres/winres.json                      # Pure-Go manifest metadata (asInvoker, PerMonitorV2, Win11)
├── frontend/
│   ├── index.html                          # Single-window Stratix shell
│   ├── styles/colors_and_type.css          # Stratix tokens + local @font-face
│   ├── styles/app.css                      # Layouts for screens 1a–1l (using 1g timeline)
│   ├── fonts/                              # Ubuntu & Ubuntu Mono .ttf copied from mockup archive
│   ├── state.js                            # Pure JS state/format helpers (tested via node --test)
│   └── app.js                              # DOM renderer + Wails RPC/event wiring
├── tests/
│   └── frontend_state_test.mjs             # Unit tests for UI state machine & formatting (outside embed)
└── internal/
    ├── platform/
    │   ├── platform.go                     # HostStatus, EvaluateHost, interface types
    │   ├── platform_windows.go             # IsElevated, RelaunchElevated, RtlGetVersion, CPU vendor
    │   └── platform_test.go
    ├── discovery/
    │   ├── types.go                        # MediaType, BusType, Eligibility, SanitizeMethod, DriveInfo
    │   ├── classifier.go                   # USB VID/PID, SANICAP, ATA W217/W59, BuildDriveInfo
    │   ├── prober_windows.go               # Pure-Go go-ole WMI + Storage/Disk IOCTLs
    │   └── discovery_test.go
    ├── systemguard/
    │   ├── guard.go                        # TopologySnapshot, Evaluate (active host only, fail-closed)
    │   ├── windows_sources.go              # FindFirstVolumeW, extents, OS/boot/WinRE/pagefile/dump/pool
    │   └── guard_test.go
    ├── volumecontrol/
    │   ├── control.go                      # VolumeAPI interface, VolumeLease, LockAndDismount
    │   ├── control_windows.go              # Win32 volume GUID + FSCTL_LOCK/DISMOUNT_VOLUME
    │   └── control_test.go
    ├── targetguard/
    │   ├── guard.go                        # PreFlightResult, AuthorizedTarget, RunPreFlight, AuthorizeAndOpen
    │   └── guard_test.go
    ├── wipeengine/
    │   ├── types.go                        # WipeMethod, WipeOutcome, WipeProgress, WipeResult, RawDisk
    │   ├── overwrite.go                    # 1 MiB chunk-by-chunk overwrite + flush + read-back verifier
    │   ├── sanitize.go                     # Windows IOCTL_STORAGE_REINITIALIZE_MEDIA runner (no fallback)
    │   ├── rawdisk_windows.go              # CreateFileW unbuffered/write-through, VirtualAlloc, IOCTLs
    │   └── engine_test.go
    ├── reporting/
    │   ├── report.go                       # WipeReport, DefaultFilename, FormatText (1l verbatim)
    │   └── report_test.go
    └── gui/
        ├── app.go                          # Wails App RPC controller, lease lifecycle, events, close guard
        └── app_test.go
```

---

### Task 1: Project Scaffolding, Manifest Config & `internal/platform`

**Files:**
- Create: `cleanslate/go.mod`, `cleanslate/.gitignore`, `cleanslate/wails.json`, `cleanslate/winres/winres.json`
- Create: `cleanslate/internal/platform/platform.go`
- Create: `cleanslate/internal/platform/platform_windows.go`
- Test: `cleanslate/internal/platform/platform_test.go`

**Interfaces:**
- Produces:
  - `type HostStatus struct { OSName string; Build uint32; Arch string; CPUVendor string; SupportedOS bool; IsAMD bool; Warning string; BlockReason string }`
  - `func EvaluateHost(build uint32, arch string, cpuVendor string) HostStatus`
  - `type Service interface { IsElevated() (bool, error); RelaunchElevated() error; HostInfo() HostStatus }`
  - `func NewWindowsService() Service`

- [ ] **Step 1: Initialize `cleanslate` git repository, `go.mod`, `.gitignore`, `wails.json`, and `winres/winres.json`**

Create `C:\code\Clean Slate\cleanslate\`, run `git init`, initialize `go mod init cleanslate`, and pin required modules (`golang.org/x/sys`, `github.com/go-ole/go-ole`, `github.com/wailsapp/wails/v2`).
Configure `winres/winres.json` with `execution-level: "asInvoker"`, `dpi-awareness: "per monitor v2"`, product name `"Clean Slate"`, version `"1.0.0.0"`, and Windows 10/11 compatibility GUID `{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}`.
Configure `wails.json` with `"name": "Clean Slate"`, `"outputfilename": "cleanslate"`, `"frontend:install": ""`, `"frontend:build": ""`.

- [ ] **Step 2: Write failing tests in `cleanslate/internal/platform/platform_test.go`**

```go
func TestEvaluateHost_Windows11AMD(t *testing.T) {
    got := EvaluateHost(26100, "amd64", "AuthenticAMD")
    // SupportedOS == true, IsAMD == true, BlockReason == "", Warning == ""
}

func TestEvaluateHost_Windows11NonAMDWarns(t *testing.T) {
    got := EvaluateHost(22631, "amd64", "GenuineIntel")
    // SupportedOS == true, IsAMD == false, BlockReason == "", Warning != ""
}

func TestEvaluateHost_Windows10Blocked(t *testing.T) {
    got := EvaluateHost(19045, "amd64", "AuthenticAMD")
    // SupportedOS == false, BlockReason != "" (mentions Windows 11)
}

func TestEvaluateHost_NonAMD64ArchBlocked(t *testing.T) {
    got := EvaluateHost(26100, "arm64", "AuthenticAMD")
    // SupportedOS == false, BlockReason != "" (mentions x64)
}
```

- [ ] **Step 3: Run test to verify failure**

Run: `& "C:\Program Files\Go\bin\go.exe" test -v ./internal/platform` (cwd `cleanslate`)
Expected: FAIL — `EvaluateHost` undefined.

- [ ] **Step 4: Implement `platform.go` and `platform_windows.go`**

- In `platform.go`: define `HostStatus`, `Service`, and `EvaluateHost(build uint32, arch, cpuVendor string) HostStatus` enforcing `build >= 22000` and `arch == "amd64"`, flagging `IsAMD = (cpuVendor == "AuthenticAMD")` with a non-blocking compatibility warning when non-AMD on Win11 x64.
- In `platform_windows.go`: implement `NewWindowsService()`:
  - `IsElevated()` via `windows.OpenCurrentProcessToken` + `token.IsElevated()`.
  - `RelaunchElevated()` via `os.Executable()` + `windows.ShellExecute(0, "runas", exe, "", dir, windows.SW_SHOWNORMAL)`.
  - `HostInfo()` via `windows.RtlGetVersion()`, `runtime.GOARCH`, and registry `HKLM\HARDWARE\DESCRIPTION\System\CentralProcessor\0\VendorIdentifier`.

- [ ] **Step 5: Run tests to verify pass**

Run: `& "C:\Program Files\Go\bin\go.exe" test -v ./internal/platform`
Expected: PASS (all 4 tests + compilation of Windows bindings).

- [ ] **Step 6: Commit**

```bash
git add .gitignore go.mod go.sum wails.json winres/winres.json internal/platform
git commit -m "feat: scaffold Clean Slate Go module and Windows platform checks"
```

---

### Task 2: Domain Models & Physical Drive Discovery (`internal/discovery`)

**Files:**
- Create: `cleanslate/internal/discovery/types.go`
- Create: `cleanslate/internal/discovery/classifier.go`
- Create: `cleanslate/internal/discovery/prober_windows.go`
- Test: `cleanslate/internal/discovery/discovery_test.go`

**Interfaces:**
- Consumes: none
- Produces:
  - `type MediaType string` (`MediaHDD`, `MediaSSD`, `MediaNVMe`, `MediaSCM`, `MediaUnknown`)
  - `type BusType string` (`BusSATA`, `BusNVMe`, `BusUSB`, `BusSAS`, `BusRAID`, `BusSpaces`, `BusUnknown`, etc.)
  - `type Eligibility string` (`EligibleOverwrite`, `EligibleNativeSanitize`, `Protected`, `Blocked`)
  - `type SanitizeMethod string` (`SanitizeNone`, `SanitizeBlockErase`, `SanitizeCryptoErase`, `SanitizeDefault`, `SanitizeSATADefault`)
  - `type StableIdentity struct { Serial string; UniqueID string; Model string; CapacityBytes uint64; Bus BusType; Media MediaType }`
  - `func (s StableIdentity) DisplaySerial() string`
  - `func (s StableIdentity) Matches(other StableIdentity) bool`
  - `type VolumeSummary struct { GUID string; MountPoint string; Label string; FileSystem string; SizeBytes uint64; Role string; IsForeignOS bool }`
  - `type DriveInfo struct { DiskNumber uint32; DevicePath string; Identity StableIdentity; LogicalSectorBytes uint32; PhysicalSectorBytes uint32; SpindleRPM uint32; IsUSB bool; USBBridge string; Volumes []VolumeSummary; NativeSanitizeSupported bool; NativeSanitizeMethod SanitizeMethod; NativeSanitizeNote string; Eligibility Eligibility; StatusLabel string; BlockReasons []string; ForeignOSPartitions []string }`
  - `type RawDiskProbe struct { DiskNumber uint32; DevicePath string; Model string; WMISerial string; IOCTLSerial string; UniqueID string; WMICapacityBytes uint64; IOCTLCapacityBytes uint64; LogicalSectorBytes uint32; PhysicalSectorBytes uint32; Bus BusType; WMIMediaType uint16; SpindleSpeed uint32; IncursSeekPenalty *bool; PnPDeviceID string; NVMeSanicap *uint32; ATAWord217 *uint16; ATAWord59 *uint16; IsReadOnly bool; IsOffline bool; Volumes []VolumeSummary }`
  - `func BuildDriveInfo(p RawDiskProbe) DriveInfo`
  - `type DiskProber interface { Enumerate(ctx context.Context) ([]DriveInfo, error); ProbeDevicePath(ctx context.Context, devicePath string) (RawDiskProbe, error) }`
  - `func NewWindowsProber() DiskProber`

- [ ] **Step 1: Write failing tests in `cleanslate/internal/discovery/discovery_test.go`**

```go
func TestBuildDriveInfo_InternalSATAHDD(t *testing.T) {
    // WMIMediaType=3 (HDD), BusSATA, valid serial & matching WMI/IOCTL capacity -> EligibleOverwrite, MediaHDD
}

func TestBuildDriveInfo_USBSSDWithSeekPenaltyTrueStaysBlockedWhenWord217Missing(t *testing.T) {
    // Review Focus #3: BusUSB, WMIMediaType=0, IncursSeekPenalty=true, ATAWord217=nil
    // MUST produce MediaUnknown and Eligibility==Blocked (never HDD!)
}

func TestBuildDriveInfo_USBSATAHDDConfirmedByATAWord217RPM(t *testing.T) {
    // BusUSB, WMIMediaType=0, ATAWord217=5400, valid serial, PnPDeviceID="USB\\VID_152D&PID_0583\\..."
    // -> MediaHDD, SpindleRPM==5400, USBBridge=="152D:0583", EligibleOverwrite
}

func TestBuildDriveInfo_WhitespaceOnlySerialAndEmptyUniqueIDBlocked(t *testing.T) {
    // Review Focus #5: WMISerial="   ", IOCTLSerial="", UniqueID=""
    // -> Eligibility==Blocked, BlockReasons mentions missing serial/identity
}

func TestBuildDriveInfo_NVMeSanicapPrecedence(t *testing.T) {
    // Bit0+Bit1 set -> SanitizeBlockErase; Bit0 only -> SanitizeCryptoErase;
    // Bit2 only -> SanitizeDefault; 0 -> NativeSanitizeSupported==false, Blocked
}

func TestBuildDriveInfo_SATASSDWord59Bit12(t *testing.T) {
    // WMIMediaType=4, BusSATA, ATAWord59=0x1000 -> EligibleNativeSanitize, SanitizeSATADefault
    // WMIMediaType=4, BusSATA, ATAWord59=0x0000 -> Blocked, NativeSanitizeSupported==false
}

func TestBuildDriveInfo_CapacityConflictBlocked(t *testing.T) {
    // WMICapacityBytes != IOCTLCapacityBytes (beyond 0-byte tolerance) -> Blocked
}
```

- [ ] **Step 2: Run test to verify failure**

Run: `& "C:\Program Files\Go\bin\go.exe" test -v ./internal/discovery`
Expected: FAIL — package types/functions undefined.

- [ ] **Step 3: Implement `types.go`, `classifier.go`, and `prober_windows.go`**

- `types.go`: define all domain structs, constants, `StableIdentity.Matches` (normalizes trimmed serial/UniqueID, model, exact `CapacityBytes`, `Bus`, `Media`), and `DiskProber`.
- `classifier.go`:
  - `ParseUSBVidPid(pnpID string) string` (extracts `XXXX:YYYY` from `VID_xxxx&PID_yyyy`).
  - `ResolveMediaType(p RawDiskProbe) (MediaType, uint32)`: maps `BusNVMe` → `MediaNVMe`; `WMIMediaType` 3/4/5 → HDD/SSD/SCM; if `WMIMediaType == 0`, checks `ATAWord217` (`0x0401..0xFFFE` → `MediaHDD` with RPM, `0x0001` → `MediaSSD`, else `MediaUnknown`). Never uses `IncursSeekPenalty` to classify HDD.
  - `ResolveNativeSanitize(media MediaType, p RawDiskProbe) (bool, SanitizeMethod, string)`: applies NVMe `SANICAP` precedence (`BlockErase` → `CryptoErase` → `Default`) and SATA SSD Word 59 bit 12 (`SanitizeSATADefault`), returning explicit explanation when unavailable.
  - `BuildDriveInfo(p RawDiskProbe) DriveInfo`: validates trimmed identity (`Serial != "" || UniqueID != ""`), checks WMI vs IOCTL capacity and serial consistency, flags `IsReadOnly`/`IsOffline`, and assigns `Eligibility`, `StatusLabel`, and `BlockReasons`.
- `prober_windows.go`:
  - Uses `go-ole` (`CoInitializeEx` on locked OS thread) to query `root\Microsoft\Windows\Storage` (`MSFT_PhysicalDisk`, `MSFT_Disk`, `MSFT_Partition`, `MSFT_Volume`) and `root\cimv2` (`Win32_DiskDrive` for `PNPDeviceID`).
  - Queries Win32 IOCTLs on `\\.\PHYSICALDRIVE<n>` with read-only metadata access: `IOCTL_DISK_GET_LENGTH_INFO`, `IOCTL_DISK_GET_DRIVE_GEOMETRY_EX`, `IOCTL_STORAGE_QUERY_PROPERTY` (`StorageDeviceProperty`, `StorageAccessAlignmentProperty`, `StorageDeviceProtocolSpecificProperty` for NVMe Identify Controller CNS `0x01` bytes 328–331 and ATA Identify Device 512-byte buffer words 59 & 217).

- [ ] **Step 4: Run tests to verify pass**

Run: `& "C:\Program Files\Go\bin\go.exe" test -v ./internal/discovery`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/discovery
git commit -m "feat(discovery): implement physical drive probing and fail-closed media classification"
```

---

### Task 3: Fail-Closed Active System & Topology Guard (`internal/systemguard`)

**Files:**
- Create: `cleanslate/internal/systemguard/guard.go`
- Create: `cleanslate/internal/systemguard/windows_sources.go`
- Test: `cleanslate/internal/systemguard/guard_test.go`

**Interfaces:**
- Consumes: `discovery.DriveInfo`, `discovery.Eligibility`, `discovery.VolumeSummary`
- Produces:
  - `type VolumeExtent struct { VolumeGUID string; MountPoint string; DiskNumbers []uint32; BenignNonDisk bool; Err error }`
  - `type TopologySnapshot struct { VolumeExtents []VolumeExtent; TotalMappedVolumes int; EnumerationErr error; ActiveOSDisks map[uint32]string; ActiveBootDisks map[uint32]string; ActiveWinREDisks map[uint32]string; PagefileDisks map[uint32]string; HiberOrDumpDisks map[uint32]string; DynamicOrPoolDisks map[uint32]string; ForeignOSDisks map[uint32][]string }`
  - `type GuardResult struct { Drives []discovery.DriveInfo; GlobalBlockReason string; MappedVolumeCount int }`
  - `func Evaluate(drives []discovery.DriveInfo, topo TopologySnapshot) GuardResult`
  - `type TopologySource interface { Snapshot(ctx context.Context) (TopologySnapshot, error) }`
  - `func NewWindowsTopologySource() TopologySource`

- [ ] **Step 1: Write failing tests in `cleanslate/internal/systemguard/guard_test.go`**

```go
func TestEvaluate_ProtectsActiveOSBootWinREAndPagefile(t *testing.T) {
    // Disk 0 in ActiveOSDisks/ActiveBootDisks/ActiveWinREDisks, Disk 1 in PagefileDisks, Disk 2 clean
    // -> Disk 0 & Disk 1 become Eligibility==Protected with explicit reasons; Disk 2 stays EligibleOverwrite
}

func TestEvaluate_AllowsRetiredForeignWindowsDriveWithWarningMetadata(t *testing.T) {
    // Review Focus #5: Disk 2 has ForeignOSDisks[2] = ["EFI System Partition", "Recovery"]
    // NOT in ActiveOSDisks/ActiveBootDisks/ActiveWinREDisks
    // -> Disk 2 stays EligibleOverwrite AND DriveInfo.ForeignOSPartitions contains both entries
}

func TestEvaluate_SpannedMultiDiskVolumeProtectsAllMembers(t *testing.T) {
    // VolumeExtent with DiskNumbers: [1, 2] -> both Disk 1 and Disk 2 become Protected
}

func TestEvaluate_UnresolvedVolumeFailsClosedAcrossAllDrives(t *testing.T) {
    // One non-benign VolumeExtent with Err != nil -> GlobalBlockReason != "" and ALL drives Blocked
}

func TestEvaluate_BenignOpticalVolumeErrorDoesNotBlockAllDrives(t *testing.T) {
    // VolumeExtent with BenignNonDisk == true and Err == ERROR_NOT_READY -> Disk 1 stays Eligible
}

func TestEvaluate_StorageSpacesOrDynamicDiskProtected(t *testing.T) {
    // Disk 3 in DynamicOrPoolDisks -> Eligibility==Protected
}
```

- [ ] **Step 2: Run test to verify failure**

Run: `& "C:\Program Files\Go\bin\go.exe" test -v ./internal/systemguard`
Expected: FAIL — `Evaluate` undefined.

- [ ] **Step 3: Implement `guard.go` and `windows_sources.go`**

- `guard.go`: pure deterministic `Evaluate(drives, topo)` applying:
  1. If `topo.EnumerationErr != nil` or any `VolumeExtent` has `Err != nil && !BenignNonDisk`: set `GlobalBlockReason`, mark every drive `Blocked` with the unresolved-topology reason.
  2. Any `VolumeExtent` with `len(DiskNumbers) > 1`: mark every listed disk `Protected` (`"Spanned or multi-disk volume"`).
  3. Mark disks present in `ActiveOSDisks`, `ActiveBootDisks`, `ActiveWinREDisks`, `PagefileDisks`, `HiberOrDumpDisks`, `DynamicOrPoolDisks` as `Protected` with specific human-readable reasons (matching mockup `1c`).
  4. For non-protected drives present in `ForeignOSDisks`, populate `DriveInfo.ForeignOSPartitions` without blocking the drive.
- `windows_sources.go`: implements `NewWindowsTopologySource()` using:
  - `FindFirstVolumeW` / `FindNextVolumeW` + `GetVolumePathNamesForVolumeNameW` + `IOCTL_VOLUME_GET_VOLUME_DISK_EXTENTS` (classifying `DRIVE_CDROM` / empty removable `ERROR_NOT_READY` / `ERROR_INVALID_FUNCTION` as `BenignNonDisk`).
  - `GetSystemWindowsDirectoryW` → volume GUID → disk extents (`ActiveOSDisks`).
  - `MSFT_Disk.IsSystem`/`IsBoot` + `HKLM\SYSTEM\Setup\SystemPartition` / active BCD boot device (`ActiveBootDisks`).
  - `%SystemRoot%\System32\Recovery\ReAgent.xml` active `WinreLocation` GUID/offset mapped to disk (`ActiveWinREDisks`).
  - `HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Memory Management\ExistingPageFiles` (`PagefileDisks`) and `CrashControl\DumpFile` + active `hiberfil.sys` (`HiberOrDumpDisks`).
  - `MSFT_Disk` (`BusType == 17` Storage Spaces, `IsClustered`, LDM/Dynamic partition style) (`DynamicOrPoolDisks`).
  - Non-active EFI (`{C12A7328-...}`) / Recovery (`{DE94BBA4-...}`) partitions on other disks recorded into `ForeignOSDisks`.

- [ ] **Step 4: Run tests to verify pass**

Run: `& "C:\Program Files\Go\bin\go.exe" test -v ./internal/systemguard`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/systemguard
git commit -m "feat(systemguard): implement active-host protection and fail-closed topology checks"
```

---

### Task 4: Volume Lock/Dismount & Pre-Wipe Target Authorization (`internal/volumecontrol` & `internal/targetguard`)

**Files:**
- Create: `cleanslate/internal/volumecontrol/control.go`
- Create: `cleanslate/internal/volumecontrol/control_windows.go`
- Test: `cleanslate/internal/volumecontrol/control_test.go`
- Create: `cleanslate/internal/targetguard/guard.go`
- Test: `cleanslate/internal/targetguard/guard_test.go`

**Interfaces:**
- Consumes: `discovery.DriveInfo`, `discovery.DiskProber`, `discovery.StableIdentity`, `systemguard.TopologySource`, `systemguard.Evaluate`
- Produces:
  - `volumecontrol`:
    - `type VolumeHandle interface { Lock() error; Dismount() error; Close() error }`
    - `type VolumeAPI interface { ListVolumeExtents() ([]systemguard.VolumeExtent, error); OpenVolumeRW(guid string) (VolumeHandle, error) }`
    - `type VolumeLease struct { DiskNumber uint32; LockedVolumes []string; ... }` + `func (l *VolumeLease) Release() error`
    - `type Manager struct { ... }` + `func NewManager(api VolumeAPI) *Manager` + `func NewWindowsManager() *Manager`
    - `func (m *Manager) LockAndDismount(diskNumber uint32) (*VolumeLease, error)`
  - `targetguard`:
    - `type CheckItem struct { Name string; Detail string; Passed bool; Error string }`
    - `type PreFlightResult struct { Passed bool; Checks []CheckItem; ResolvedDrive discovery.DriveInfo; Lease *volumecontrol.VolumeLease }`
    - `type Confirmation struct { Model string; CapacityBytes uint64; SerialOrUniqueID string; Confirmed bool }`
    - `type AuthorizedTarget struct { Drive discovery.DriveInfo; Lease *volumecontrol.VolumeLease; RawHandle io.Closer; Cleanup func() error }`
    - `type HandleOpener interface { OpenAndVerify(ctx context.Context, devicePath string, expected discovery.StableIdentity) (io.Closer, error) }`
    - `type Authorizer struct { ... }`
    - `func NewAuthorizer(prober discovery.DiskProber, topo systemguard.TopologySource, vols *volumecontrol.Manager, opener HandleOpener) *Authorizer`
    - `func (a *Authorizer) RunPreFlight(ctx context.Context, selected discovery.DriveInfo) (*PreFlightResult, error)`
    - `func (a *Authorizer) AuthorizeAndOpen(ctx context.Context, selected discovery.DriveInfo, confirm Confirmation, existingLease *volumecontrol.VolumeLease) (*AuthorizedTarget, error)`

- [ ] **Step 1: Write failing tests in `control_test.go` and `guard_test.go`**

In `volumecontrol/control_test.go`:
```go
func TestLockAndDismount_SuccessSequence(t *testing.T) {
    // Calls Lock -> Dismount -> Lock on each volume on disk 1; Release closes all handles once
}

func TestLockAndDismount_RollsBackAlreadyLockedVolumesOnSecondFailure(t *testing.T) {
    // Review Focus #4: Volume 1 locks cleanly, Volume 2 fails Lock() -> Volume 1 Close() MUST be called, nil lease returned
}

func TestLockAndDismount_FailsClosedOnUnresolvedExtent(t *testing.T) {
    // Non-benign extent error -> aborts without opening any volume
}
```

In `targetguard/guard_test.go`:
```go
func TestRunPreFlight_AllFiveChecksPassAndReturnLease(t *testing.T) {
    // All 5 checks (re-enumerate, identity match, handle match, no protected/unresolved volume, lock & dismount) pass
}

func TestAuthorizeAndOpen_RejectsStaleDiskIndexSwap(t *testing.T) {
    // Review Focus #1: Disk 1 now has different serial/capacity -> returns error before OpenAndVerify is called
}

func TestAuthorizeAndOpen_RejectsHandleIdentityMismatch(t *testing.T) {
    // Opener reports opened handle has different serial/size -> returns error and releases lease
}

func TestAuthorizeAndOpen_RejectsBadConfirmationOrProtectedDisk(t *testing.T) {
    // Unchecked Confirmed==false or wrong SerialOrUniqueID or newly protected disk -> returns error
}
```

- [ ] **Step 2: Run tests to verify failure**

Run: `& "C:\Program Files\Go\bin\go.exe" test -v ./internal/volumecontrol ./internal/targetguard`
Expected: FAIL — packages undefined.

- [ ] **Step 3: Implement `volumecontrol` and `targetguard`**

- `volumecontrol/control.go`: fails closed on any non-benign unresolved extent; for every volume whose extents include `diskNumber`, opens RW, runs `Lock()` → `Dismount()` → `Lock()`; on any failure immediately closes all previously acquired handles before returning the error. `Release()` is idempotent.
- `volumecontrol/control_windows.go`: opens `\\?\Volume{GUID}` (without trailing backslash) with `GENERIC_READ | GENERIC_WRITE`, `FILE_SHARE_READ | FILE_SHARE_WRITE`, issues `FSCTL_LOCK_VOLUME` (`0x00090018`) and `FSCTL_DISMOUNT_VOLUME` (`0x00090020`).
- `targetguard/guard.go`:
  - `RunPreFlight`: executes the 5 numbered checks matching mockup `1f` (using read-only `ProbeDevicePath` for check #3 and `vols.LockAndDismount` for check #5; if any check fails, releases any acquired lease before returning).
  - `AuthorizeAndOpen`: enforces `confirm.Confirmed == true` and exact match of `Model`, `CapacityBytes`, `SerialOrUniqueID`; re-enumerates drives and matches by `StableIdentity` (not `DiskNumber` alone); re-runs `systemguard.Evaluate` ensuring `GlobalBlockReason == ""` and target is eligible; ensures volumes are locked (reusing `existingLease` if still matching target `DiskNumber`, or acquiring fresh); opens destructive handle via `HandleOpener.OpenAndVerify`, which verifies identity & capacity on the opened handle itself.

- [ ] **Step 4: Run tests to verify pass**

Run: `& "C:\Program Files\Go\bin\go.exe" test -v ./internal/volumecontrol ./internal/targetguard`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/volumecontrol internal/targetguard
git commit -m "feat(guard): implement volume lock/dismount manager and operation-layer target authorization"
```

---

### Task 5: Raw Unbuffered Overwrite & Windows API Sanitize Engine (`internal/wipeengine`)

**Files:**
- Create: `cleanslate/internal/wipeengine/types.go`
- Create: `cleanslate/internal/wipeengine/overwrite.go`
- Create: `cleanslate/internal/wipeengine/sanitize.go`
- Create: `cleanslate/internal/wipeengine/rawdisk_windows.go`
- Test: `cleanslate/internal/wipeengine/engine_test.go`

**Interfaces:**
- Consumes: `discovery.DriveInfo`, `discovery.MediaType`, `discovery.SanitizeMethod`, `discovery.Eligibility`
- Produces:
  - `type WipeMethod string` (`MethodLevel1`, `MethodLevel2`, `MethodNativeSanitize`)
  - `type WipeOutcome string` (`OutcomeCompleted`, `OutcomeFailed`, `OutcomeInconclusive`)
  - `type PassStatus struct { Index int; Name string; Pattern string; State string; BytesWritten uint64; BytesVerified uint64; Mismatches uint64; Duration time.Duration }`
  - `type WipeProgress struct { Method WipeMethod; CurrentPass int; TotalPasses int; OverallPercent float64; PassPercent float64; Passes []PassStatus; Elapsed time.Duration; Remaining time.Duration; ThroughputBps float64; CurrentOffset uint64; TotalBytes uint64; CancelAllowed bool; StatusText string }`
  - `type WipeResult struct { Method WipeMethod; Outcome WipeOutcome; Headline string; Summary string; StartedAt time.Time; EndedAt time.Time; Passes []PassStatus; SanitizeDetail string; Mismatches uint64; FailedOffset *uint64; FailedLBA *uint64; FailedChunk *uint64; LastVerifiedOffset uint64; ProgressPercent float64; ErrMessage string; VerificationScope string }`
  - `type RawDisk interface { SizeBytes() uint64; LogicalSectorBytes() uint32; WriteAt(p []byte, off int64) (int, error); ReadAt(p []byte, off int64) (int, error); Flush() error; ReinitializeMedia(method discovery.SanitizeMethod, timeoutSec uint32, disallowUnrestrictedExit bool) error; Close() error }`
  - `type BufferAllocator interface { Alloc(size int) (buf []byte, release func(), err error) }`
  - `func RunOverwrite(ctx context.Context, drive discovery.DriveInfo, disk RawDisk, method WipeMethod, opts OverwriteOptions, onProgress func(WipeProgress)) WipeResult`
  - `func RunNativeSanitize(ctx context.Context, drive discovery.DriveInfo, disk RawDisk, onProgress func(WipeProgress)) WipeResult`
  - `func OpenRawDiskWindows(devicePath string, expected discovery.StableIdentity) (RawDisk, error)`

- [ ] **Step 1: Write failing tests in `cleanslate/internal/wipeengine/engine_test.go`**

```go
func TestRunOverwrite_Level1FullZeroWriteFlushAndReadBack(t *testing.T) {
    // 2.5 MiB fake disk (Review Focus #2: non-1 MiB multiple, 512B sector aligned = 5120 sectors)
    // Assert 3 chunks written (1 MiB, 1 MiB, 0.5 MiB), Flush called >= 3 times, all bytes == 0x00, OutcomeCompleted
}

func TestRunOverwrite_Level2ThreePassesWithCryptoRandVerification(t *testing.T) {
    // 1.5 MiB fake disk, deterministic test RandReader -> Pass 1 0x00, Pass 2 0xFF, Pass 3 exact random bytes; OutcomeCompleted
}

func TestRunOverwrite_RejectsMisalignedCapacityAndNonHDD(t *testing.T) {
    // Review Focus #2: SizeBytes=1000 with LogicalSectorBytes=512 -> OutcomeFailed, 0 writes
    // MediaSSD passed to RunOverwrite -> OutcomeFailed, 0 writes
}

func TestRunOverwrite_ReadBackMismatchStopsImmediatelyWithExactLBA(t *testing.T) {
    // Inject 1 flipped byte in chunk 1 of Pass 2 -> OutcomeFailed, Mismatches==1, FailedOffset & FailedLBA exact, Pass 3 never runs
}

func TestRunOverwrite_DisconnectAndCancelReturnInconclusive(t *testing.T) {
    // Inject ErrDeviceDisconnected during Pass 2 -> OutcomeInconclusive, LastVerifiedOffset exact
    // Cancel ctx after chunk 0 -> OutcomeInconclusive, LastVerifiedOffset == 1 MiB
}

func TestRunNativeSanitize_NVMeAndSATAAndNoFallbackOnError(t *testing.T) {
    // NVMe SanitizeBlockErase -> ReinitializeMedia(SanitizeBlockErase, 3600, false) -> OutcomeCompleted
    // SATA SanitizeSATADefault returning ERROR_NOT_SUPPORTED -> OutcomeFailed, WriteAt call count == 0 (NEVER falls back!)
    // Disconnect during IOCTL -> OutcomeInconclusive
}
```

- [ ] **Step 2: Run test to verify failure**

Run: `& "C:\Program Files\Go\bin\go.exe" test -v ./internal/wipeengine`
Expected: FAIL — `RunOverwrite`/`RunNativeSanitize` undefined.

- [ ] **Step 3: Implement `types.go`, `overwrite.go`, `sanitize.go`, and `rawdisk_windows.go`**

- `overwrite.go`:
  - Validates `drive.Identity.Media == discovery.MediaHDD`, `drive.Eligibility == discovery.EligibleOverwrite`, `LogicalSectorBytes > 0`, `SizeBytes > 0`, and `SizeBytes % uint64(LogicalSectorBytes) == 0`.
  - Default `ChunkSize = 1048576` (1 MiB), aligned to `LogicalSectorBytes`; allocates two buffers via `BufferAllocator` (default `VirtualAlloc` on Windows) and defers release.
  - Per chunk: fill (`0x00`, `0xFF`, or `io.ReadFull(randReader, buf)`), `WriteAt`, verify `n == chunkSize`, `Flush()`, `ReadAt`, verify `n == chunkSize`, `bytes.Equal(writeBuf, verifyBuf)`.
  - Computes exact `VerificationScope` (`Host-addressable area, LBA 0 to <maxLBA>. Remapped sectors and host-protected areas are not accessible to the tool and were not verified.`).
  - Throttles `onProgress` to 250 ms (plus start/end of every pass) with rolling 10 s throughput window.
- `sanitize.go`:
  - Validates `drive.Identity.Media` is `MediaNVMe` or `MediaSSD` and `drive.NativeSanitizeSupported == true`.
  - Emits progress (`CancelAllowed: false`) immediately before calling `disk.ReinitializeMedia(drive.NativeSanitizeMethod, 3600, false)`.
  - Maps `nil` → `OutcomeCompleted`, disconnect errors → `OutcomeInconclusive`, other errors → `OutcomeFailed`. Never calls `WriteAt`.
- `rawdisk_windows.go`:
  - Opens `devicePath` with `CreateFileW(GENERIC_READ|GENERIC_WRITE, 0, nil, OPEN_EXISTING, FILE_FLAG_NO_BUFFERING|FILE_FLAG_WRITE_THROUGH, 0)` (falling back to `FILE_SHARE_READ|FILE_SHARE_WRITE` only if required after volume lock, while re-verifying identity and `IOCTL_DISK_GET_LENGTH_INFO` on the opened handle).
  - Implements `VirtualAlloc` (`MEM_COMMIT|MEM_RESERVE`, `PAGE_READWRITE`) / `VirtualFree` allocator.
  - Implements `IOCTL_STORAGE_REINITIALIZE_MEDIA` (`0x002D1600`, `CTL_CODE(IOCTL_STORAGE_BASE, 0x0590, METHOD_BUFFERED, FILE_READ_ACCESS | FILE_WRITE_ACCESS)`): marshals `STORAGE_REINITIALIZE_MEDIA` struct (`Version`, `Size`, `TimeoutInSeconds`, `SanitizeOption` with `Method` & `Flags`) for NVMe, or passes `nil`/0-length input buffer for `SanitizeSATADefault`.
  - Classifies Windows disconnect errors (`ERROR_DEVICE_NOT_CONNECTED`, `ERROR_NO_SUCH_DEVICE`, `ERROR_BAD_UNIT`, `ERROR_DEV_NOT_EXIST`) as `ErrDeviceDisconnected`.

- [ ] **Step 4: Run tests to verify pass**

Run: `& "C:\Program Files\Go\bin\go.exe" test -v ./internal/wipeengine`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/wipeengine
git commit -m "feat(wipeengine): implement 1 MiB unbuffered read-back overwrite and Win11 native sanitize"
```

---

### Task 6: Deterministic Wipe Reporting (`internal/reporting`)

**Files:**
- Create: `cleanslate/internal/reporting/report.go`
- Test: `cleanslate/internal/reporting/report_test.go`

**Interfaces:**
- Consumes: `discovery.DriveInfo`, `wipeengine.WipeResult`, `platform.HostStatus`
- Produces:
  - `type ReportRow struct { Key string; Value string }`
  - `type WipeReport struct { Filename string; Outcome string; Rows []ReportRow; PlainText string }`
  - `func DefaultFilename(t time.Time) string`
  - `func BuildReport(drive discovery.DriveInfo, res wipeengine.WipeResult, host platform.HostStatus, toolVersion string, now time.Time) WipeReport`

- [ ] **Step 1: Write failing tests in `cleanslate/internal/reporting/report_test.go`**

```go
func TestDefaultFilename(t *testing.T) {
    // 2026-11-28 04:52:07 -> "cleanslate-20261128-045207.txt"
}

func TestBuildReport_CompletedLevel2ContainsRequiredFieldsAndDisclaimers(t *testing.T) {
    // Assert PlainText contains Outcome COMPLETED, model, serial, exact byte capacity,
    // all 3 pass rows, verification scope LBA range, remapped/HPA note,
    // legacy non-certification disclaimer, Host "Windows 11 x64, AMD", Tool version "Clean Slate 1.0.0"
}

func TestBuildReport_FailedAndInconclusiveAndNativeSanitize(t *testing.T) {
    // Assert FAILED records failing offset/LBA/error; INCONCLUSIVE records last verified offset;
    // NativeSanitize records IOCTL_STORAGE_REINITIALIZE_MEDIA method & Microsoft non-guarantee scope
}
```

- [ ] **Step 2: Run test to verify failure**

Run: `& "C:\Program Files\Go\bin\go.exe" test -v ./internal/reporting`
Expected: FAIL — `BuildReport` undefined.

- [ ] **Step 3: Implement `report.go`**

Format aligned `Key` / `Value` rows matching mockup `1l` verbatim (using CRLF `\r\n` for Windows Notepad compatibility in `PlainText` while keeping structured `Rows` for the UI preview grid).

- [ ] **Step 4: Run tests to verify pass**

Run: `& "C:\Program Files\Go\bin\go.exe" test -v ./internal/reporting`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/reporting
git commit -m "feat(reporting): add deterministic Clean Slate plain-text wipe report generator"
```

---

### Task 7: Wails v2 Backend Bridge (`internal/gui`) & Entry Point (`main.go`)

**Files:**
- Create: `cleanslate/internal/gui/app.go`
- Test: `cleanslate/internal/gui/app_test.go`
- Create: `cleanslate/main.go`

**Interfaces:**
- Consumes: `platform.Service`, `discovery.DiskProber`, `systemguard.TopologySource`, `targetguard.Authorizer`, `wipeengine.RunOverwrite`, `wipeengine.RunNativeSanitize`, `reporting.BuildReport`
- Produces:
  - `type RuntimeBridge interface { Emit(event string, data any); SaveFileDialog(defaultFilename string) (string, error); ClipboardSetText(text string) error; Quit() }`
  - `type StartupState struct { Elevated bool; Host platform.HostStatus; ToolVersion string }`
  - `type ScanResult struct { Drives []discovery.DriveInfo; GlobalBlockReason string; ScannedAt string }`
  - `type StartWipeRequest struct { DiskNumber uint32; Method wipeengine.WipeMethod; ConfirmModel string; ConfirmCapacityBytes uint64; ConfirmSerialOrUniqueID string; Confirmed bool }`
  - `type App struct { ... }` with Wails-bound methods:
    - `GetStartupState() StartupState`
    - `RelaunchElevated() error`
    - `ScanDrives() (ScanResult, error)`
    - `RunSafetyChecks(diskNumber uint32, method wipeengine.WipeMethod) (PreFlightResponse, error)`
    - `CancelPreFlight() error`
    - `StartWipe(req StartWipeRequest) error`
    - `CancelWipe() error`
    - `GetLastResult() (*WipeCompletePayload, error)`
    - `CopyReport() error`
    - `SaveReport() (string, error)`
    - `CanClose() bool` (returns `false` when wipe is active)

- [ ] **Step 1: Write failing tests in `cleanslate/internal/gui/app_test.go`**

```go
func TestApp_NonElevatedStartupBlocksDriveScan(t *testing.T) {
    // Elevated==false -> GetStartupState().Elevated==false; ScanDrives returns elevation error without probing disks
}

func TestApp_CancelPreFlightReleasesHeldVolumeLease(t *testing.T) {
    // Review Focus #4: RunSafetyChecks acquires lease -> CancelPreFlight releases lease; Shutdown also releases lease
}

func TestApp_StartWipeRunsAsyncEmitsProgressAndCompleteAndLocksClose(t *testing.T) {
    // StartWipe -> CanClose()==false while running -> emits "wipe:progress" and "wipe:complete" ->
    // CanClose()==true after completion -> CopyReport/SaveReport operate on built report
}

func TestApp_StartWipeRejectsConcurrentWipeOrMismatchedConfirmation(t *testing.T) {
    // Second StartWipe while running returns error; invalid confirmation returns error
}
```

- [ ] **Step 2: Run test to verify failure**

Run: `& "C:\Program Files\Go\bin\go.exe" test -v ./internal/gui`
Expected: FAIL — `gui.App` undefined.

- [ ] **Step 3: Implement `internal/gui/app.go` and `main.go`**

- `internal/gui/app.go`: mutex-protected controller enforcing state transitions (`Idle` → `PreFlight` → `Wiping` → `Idle`), guaranteeing `VolumeLease.Release()` on `CancelPreFlight`, `Shutdown`, and after wipe finishes; wires `RuntimeBridge` to Wails `runtime.EventsEmit`, `runtime.SaveFileDialog`, `runtime.ClipboardSetText`, `runtime.Quit`.
- `main.go`: guarded with `//go:build !test`, embeds `all:frontend`, strips `frontend/` prefix via `fs.Sub`, creates `wails.Run` window titled `"Clean Slate"` (`960×640`, min `900×600`, light background `#FFFFFF`), hooks `OnStartup`, `OnBeforeClose` (prevents close while `Wiping` unless user confirms), `OnShutdown`.

- [ ] **Step 4: Run tests to verify pass**

Run: `& "C:\Program Files\Go\bin\go.exe" test -v ./internal/...`
Expected: PASS across all 7 backend packages.

- [ ] **Step 5: Commit**

```bash
git add internal/gui main.go
git commit -m "feat(gui): implement Wails controller, lease lifecycle, and Clean Slate entry point"
```

---

### Task 8: Embedded Stratix Frontend (`frontend/`) & Production `.exe` Build Verification

**Files:**
- Create: `cleanslate/frontend/fonts/*.ttf` (copy Ubuntu & Ubuntu Mono `.ttf` files from `Disk wipe application UI mockups-project.zip`)
- Create: `cleanslate/frontend/styles/colors_and_type.css` (copy from mockup archive, fix relative `../fonts/` paths)
- Create: `cleanslate/frontend/styles/app.css`
- Create: `cleanslate/frontend/index.html`
- Create: `cleanslate/frontend/state.js`
- Test: `cleanslate/tests/frontend_state_test.mjs`
- Create: `cleanslate/frontend/app.js`

**Interfaces:**
- Consumes: Wails runtime bindings `window.go.gui.App.*` (`GetStartupState`, `RelaunchElevated`, `ScanDrives`, `RunSafetyChecks`, `CancelPreFlight`, `StartWipe`, `CancelWipe`, `GetLastResult`, `CopyReport`, `SaveReport`) and `window.runtime.EventsOn('wipe:progress' | 'wipe:complete', ...)`
- Produces: Complete offline single-window UI implementing mockup screens `1a`, `1b`, `1c`, `1d`, `1e` (HDD + SSD/NVMe states), `1f`, `1g` (pass timeline + native sanitize single-stage variant), `1i`, `1j`, `1k`, `1l`.

- [ ] **Step 1: Copy Stratix fonts & tokens into `cleanslate/frontend/` and write failing JS state tests in `tests/frontend_state_test.mjs`**

Copy `Ubuntu*.ttf` and `colors_and_type.css` from the mockup archive into `cleanslate/frontend/fonts/` and `cleanslate/frontend/styles/`.
Write `tests/frontend_state_test.mjs` using Node's built-in `node:test` and `node:assert/strict` (zero npm installs):
```js
test('deriveMethodCards enables Level 1 & 2 for HDD and disables native sanitize', ...);
test('deriveMethodCards enables native sanitize for eligible NVMe/SSD and disables overwrite', ...);
test('canStartWipe requires all 5 checks passed AND checkbox checked', ...);
test('formatBytes and formatDuration render human-readable telemetry matching 1g', ...);
```

- [ ] **Step 2: Run JS test to verify failure**

Run: `node --test cleanslate/tests/frontend_state_test.mjs`
Expected: FAIL — `../frontend/state.js` not found.

- [ ] **Step 3: Implement `state.js`, `index.html`, `styles/app.css`, and `app.js`**

- Match Stratix tokens (`#00A9E0`, `#6CC24A`, `#3D5567`, `#2A3B48`, `#E35205`, `#FFB81C`, `#F1F3F5`, `#E3E7EA`, `#D0D0CE`) and layout dimensions (`300px` left rail, breadcrumb bar, target banner, radio cards, 5-check list, orange confirmation box with foreign-OS partition note when present, `1g` vertical pass timeline + 4-column telemetry grid, native sanitize single-stage timeline with disabled cancel once in-flight, Completed/Failed/Inconclusive result cards, monospace `1l` report viewer with `Copy` & `Save Report…`).
- Use inline SVG line icons only (no emoji, no CDN).
- Wire `Cancel Wipe` confirmation prompt and graceful non-AMD host warning banner.

- [ ] **Step 4: Run JS tests, generate Windows `.syso` manifest resource, run all Go tests, and compile standalone `cleanslate.exe`**

Run (PowerShell, cwd `C:\code\Clean Slate\cleanslate`):
1. `node --test tests/frontend_state_test.mjs` — Expected: PASS.
2. Generate `rsrc_windows_amd64.syso` from `winres/winres.json` via pure-Go `go-winres` (`$env:CGO_ENABLED="0"; & "C:\Program Files\Go\bin\go.exe" run github.com/tc-hib/go-winres@latest make --arch amd64`).
3. `& "C:\Program Files\Go\bin\go.exe" test -v ./...` — Expected: all tests PASS.
4. `$env:CGO_ENABLED="0"; $env:GOOS="windows"; $env:GOARCH="amd64"; & "C:\Program Files\Go\bin\go.exe" build -tags desktop,production -ldflags "-H windowsgui -s -w" -trimpath -o build/bin/cleanslate.exe .` — Expected: exit 0, produces single standalone `build/bin/cleanslate.exe`.

- [ ] **Step 5: Commit**

```bash
git add frontend tests rsrc_windows_amd64.syso
git commit -m "feat(ui): embed Stratix Clean Slate frontend and verify single-exe build"
```

---

## Pre-Release Manual Hardware Validation Checklist (Post-Implementation)

Before using `cleanslate.exe` operationally, validate on Windows 11 AMD x64 with **disposable drives only**:
- [ ] Non-elevated launch displays `1a` and relaunches cleanly via UAC.
- [ ] System/boot/pagefile disks display `Protected` and cannot proceed to `Method`.
- [ ] Internal SATA HDD: Level 1 (`0x00`), Level 2 (`0x00`/`0xFF`/`crypto/rand`), and mid-wipe Cancel (`Inconclusive`).
- [ ] USB-to-SATA HDD enclosure: ATA Word 217 classification, unplug-mid-wipe (`Inconclusive`), unknown-bridge USB stick (`Blocked`).
- [ ] Internal NVMe SSD & SATA SSD: capability probe (`SANICAP` / Word 59) and `IOCTL_STORAGE_REINITIALIZE_MEDIA` behavior (confirming zero fallback on unsupported/rejected driver).
- [ ] Save and Copy plain-text report (`cleanslate-YYYYMMDD-HHMMSS.txt`).

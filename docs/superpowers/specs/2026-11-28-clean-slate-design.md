# Clean Slate — Release 1 Design Document

**Date:** 2026-11-28  
**Status:** Approved (2026-11-28)  
**Target Platform:** Windows 11 x64 on AMD processors  
**Proposed Project Directory:** `C:\code\Clean Slate\cleanslate\` *(agent call — keeps the new Go module cleanly isolated from the reference `goWipeMe\` repo and source `.zip` archives)*

---

## 1. Intent & Why

**Clean Slate** is a lightweight, standalone Windows 11 desktop executable written in pure Go for securely erasing physical storage drives (internal and USB-connected external drives). It replaces ad-hoc scripts and heavy multi-runtime tools with a single compiled `.exe` (`cleanslate.exe`) that enforces fail-closed drive protection, explicit target identity re-verification, honest HDD vs. SSD/NVMe sanitization methods, and auditable plain-text wipe reports.

The UI and operator workflow are taken directly from the Stratix-styled UI mockup (`Drive Wipe Mockups.dc.html`, screens `1a`–`1l` using progress view `1g`), branded as **Clean Slate**.

---

## 2. Goals, Non-Goals, and Anti-Goals

### Goals (Release 1)
- Single compiled Windows 11 x64 `.exe` built with `CGO_ENABLED=0` (pure Go, no `.NET` runtime, no Node/npm/Bun/Svelte build toolchain).
- Faithfully implement the mockup's single-window workflow: Elevation gate (`1a`), Target inspection (`1b`–`1d`), Method selection (`1e`), Safety checks & confirmation (`1f`), Pass-timeline wipe progress (`1g`), Result (`1i`–`1k`), and Plain-text report (`1l`).
- Protect all active OS, boot/EFI, recovery, pagefile/hibernation/crash-dump, multi-disk/spanned/Storage Spaces/RAID, and unresolved-topology disks **fail-closed** at both UI and operation layers.
- Support both internal drives and USB-connected external drives under identical identity-revalidation and safety rules.
- Implement HDD overwrite **Level 1** (single pass `0x00`) and **Level 2** (legacy three-pass `0x00` → `0xFF` → incremental `crypto/rand`), both using 1 MiB sector-aligned, unbuffered, write-through I/O with per-chunk flush and full byte-for-byte read-back verification.
- Implement SSD/NVMe device-native sanitization via Windows' documented `IOCTL_STORAGE_REINITIALIZE_MEDIA` API as a separate, explicitly chosen method with **zero silent fallback** to overwrite.
- Produce a structured three-state outcome (`Completed`, `Failed`, `Inconclusive`) and exportable plain-text report (`cleanslate-YYYYMMDD-HHMMSS.txt`) with honest verification-scope boundaries.

### Non-Goals (Release 1)
- Windows 10, Windows on ARM64, or Intel CPU compatibility promises (initial scope is Windows 11 x64 on AMD).
- Offline/bootable media mode or wiping the active Windows system/boot drive.
- Raw protocol passthrough sanitization (`IOCTL_STORAGE_PROTOCOL_COMMAND` NVMe Sanitize or `IOCTL_ATA_PASS_THROUGH` ATA Secure Erase).
- Free-space file wiping, file shredding, partition formatting, or disk imaging/restore.
- Claims of DoD certification, NIST compliance, or guaranteed unrecoverability of remapped/host-protected storage areas.

### Anti-Goals (Unacceptable Even If Code "Works")
- Silently substituting host overwrite when native SSD/NVMe sanitize is unavailable, blocked by a USB bridge, or returns an error.
- Enabling overwrite on `Unknown` or `SCM` media types.
- Relying on Windows `PHYSICALDRIVE<n>` index alone without re-verifying stable device identity and capacity immediately before destructive writes.
- Enforcing safety checks only in the UI rather than independently inside the destructive operation layer.
- Reporting `Completed` after any read-back mismatch, short write, short read, I/O error, cancellation, or device disconnect.
- Running destructive automated tests against live/production disks.

---

## 3. Constraints & Environment

- **Toolchain:** Go `1.27.4` (`windows/amd64`, `CGO_ENABLED=0`), no `gcc`, no Node/npm/Bun build pipeline.
- **Runtime:** Windows 11 x64 (AMD) with inbox Microsoft Edge WebView2 Runtime.
- **Privilege model:** The executable's embedded Windows application manifest uses `asInvoker` *(agent call — required so non-elevated launches display Screen `1a` rather than triggering an unexplained OS UAC prompt before the UI loads)*. When not elevated, no drive or storage queries execute; clicking **Restart as Administrator** invokes `ShellExecuteW` with verb `"runas"` on the current executable path and exits the non-elevated instance if launch succeeds.
- **Offline self-containment:** All Stratix CSS tokens, local `Ubuntu` / `Ubuntu Mono` `.ttf` fonts (copied from the mockup project archive), and inline Lucide-style SVG icons are embedded via `//go:embed`. Zero external network/CDN requests at runtime.
- **Hardware validation gate:** Unit tests mock OS/storage interfaces; real destructive behavior must be validated manually on disposable drives (SATA HDD, SATA SSD, NVMe, USB-to-SATA, USB-to-NVMe) before declaring production readiness.

---

## 4. Architecture Approaches Considered

| Approach | Summary | Trade-offs | Decision |
|---|---|---|---|
| **1. Wails v2 + Embedded Vanilla HTML/CSS/JS** | Pure-Go Wails v2 shell over Windows 11's inbox WebView2 runtime; static HTML + Stratix CSS/fonts + vanilla JS embedded via `//go:embed`. Zero Node/bundler, zero CGO, plain `go build`. | Relies on Windows 11's built-in WebView2 (~50–80 MB idle RAM, ~12–18 MB `.exe`), but gives exact 1:1 visual fidelity to the Stratix mockups plus built-in Go↔JS RPC, event push, clipboard, and native Save File dialog. | **Selected** (recommended & approved by user) |
| **2. Direct `go-webview2` + Embedded Static UI** | Same embedded UI and pure-Go backend, calling `go-webview2` directly without Wails. | Slightly smaller `.exe` (~8–12 MB), but requires hand-rolling Go↔JS RPC, progress event push, DPI handling, clipboard, and Win32 `GetSaveFileNameW`. | Rejected |
| **3. Pure-Go GPU Native UI (`gioui.org`)** | Direct3D/OpenGL native UI rendered in Go with embedded Ubuntu fonts; no WebView2. *(Fyne dropped for CGO requirement; `walk` dropped for inability to match mockup visuals.)* | Zero WebView2 dependency and ~20 MB RAM, but significantly more UI code and effort to reproduce Stratix cards, pills, `1g` timeline, and text selection. | Rejected |

---

## 5. User Workflow & UI Specification

The application opens a single resizable desktop window (`960×640` default, `900×600` minimum *(agent call)*) titled **Clean Slate**, using the Stratix Design System light palette (`#00A9E0` blue, `#6CC24A` green, `#3D5567` / `#2A3B48` slate, `#E35205` orange, `#FFB81C` yellow, `#FFFFFF` / `#F1F3F5` surfaces) and local `Ubuntu` / `Ubuntu Mono` fonts.

### Screen Flow (`1a` → `1l`)

1. **Elevation Gate (`1a`)**
   - Shown immediately if `IsElevated()` is false.
   - Displays Stratix blue→green accent bar, "Administrator access required", message confirming no drives have been read, **Close** and **Restart as Administrator** buttons, and footer badge (`Windows 11 x64 · AMD`, or detected host warning if running on non-AMD/unsupported host).
   - If the user cancels the UAC prompt, stays on `1a` and displays a calm inline note that elevation was cancelled.

2. **Main Layout Shell (`1b`–`1l`)**
   - **Left Rail (`300px` fixed):** Header `PHYSICAL DRIVES` + `Rescan` link (hidden when locked). Lists every enumerated physical disk with model, compact metadata (`Disk N · Size · Media · Bus`), and colored status dot:
     - Green (`#6CC24A`): Eligible (`Eligible · overwrite` or `Eligible · native sanitize`)
     - Slate (`#3D5567`): Protected (`Protected · ...`)
     - Orange (`#E35205`): Blocked (`Blocked · ...`)
   - Footer shows `N drives found · scanned HH:MM:SS`, or `Drive selection is locked while a wipe is running.` during `Confirm` and `Wipe`.
   - **Right Pane:** Top breadcrumb stepper (`Target / Method / Confirm / Wipe / Report`) with active blue underline. From `Method` through `Result`, displays the compact **Target Summary Banner** (model, capacity, monospace serial, device path, bus/media). Footer holds context footnote + Secondary / Primary buttons.

3. **Target Selection (`1b`–`1d`)**
   - Shows drive model heading, 2-column identity grid (`Capacity`, `Media type`, `Serial`, `Bus`, `Device path`, `Sector size`), `VOLUMES ON THIS DRIVE` list, and status notice:
     - **Eligible (`1b`):** Green-tinted banner (`Eligible for overwrite` or `Eligible for device-native sanitize`), primary button **Choose Method** enabled.
     - **Protected (`1c`) / Blocked (`1d`):** Orange-bordered banner listing every blocking reason as bullets; **Choose Method** disabled.
   - Also displays a top-level fail-closed alert if a global topology/volume-mapping failure blocks all drives.

4. **Method Selection (`1e`)**
   - Three mutually exclusive radio cards:
     - **Level 1 · Single-pass overwrite:** `0x00` across addressable area + full read-back comparison. Enabled only for positively identified eligible HDDs.
     - **Level 2 · Legacy three-pass overwrite:** Pass 1 `0x00`, Pass 2 `0xFF`, Pass 3 `crypto/rand` incremental read-back. Explicitly displays the legacy/non-certification note. Enabled only for positively identified eligible HDDs.
     - **Device-native sanitize:** Windows `IOCTL_STORAGE_REINITIALIZE_MEDIA` (drive firmware sanitize). Enabled only for positively identified SSD/NVMe drives whose capability check confirms Windows sanitize support. When unavailable (e.g., HDD, unsupported USB bridge, or unsupported firmware), rendered dashed/disabled with exact reason.
   - Time estimate shown on HDD cards is derived from capacity using a conservative nominal rate *(agent call: ~100 MB/s baseline for initial estimate, clearly prefixed "est.")* and refined live during execution.
   - Footer: `"Methods are never substituted. If the selected method fails, the wipe stops."`, **Back**, **Run Safety Checks**.

5. **Safety Checks + Confirmation (`1f`)**
   - Clicking **Run Safety Checks** locks the left rail and executes a dry-run/pre-flight check sequence (re-enumeration, identity match, handle identity/size check, protected/unresolved volume check, and volume-lockability / dismount dry check *(agent call: see §6.4 on lock timing)*).
   - Displays all 5 check rows with green checkmarks (or orange failure icon + exact error detail if any check fails, keeping **Wipe Drive** disabled):
     1. Drives re-enumerated
     2. Target identity matches selection
     3. Opened device handle matches target
     4. No protected or unresolved volume on target
     5. Target volumes locked and dismounted (or ready/locked — see §6.4)
   - Orange-bordered irreversible warning box naming the selected method, target drive, and affected volume(s), containing the confirmation checkbox:
     > `I confirm that <Model>, <Capacity>, serial <Serial> is the drive I intend to erase.`
   - Primary danger button (**Wipe Drive**, `#E35205`) stays disabled until all 5 checks pass AND the checkbox is checked.
   - Footnote: `"Checks run again when you press Wipe Drive."` Clicking **Back** unlocks the drive list and releases any held pre-flight handles cleanly.

6. **Wipe Progress (`1g` — Pass Timeline)**
   - Left rail remains locked; window close (`X`) is intercepted with a confirmation prompt while a wipe is active *(agent call)*.
   - **For HDD Overwrite (Level 1 / Level 2):**
     - Header: `Wiping · Pass X of Y` + `NN% overall`.
     - Vertical pass timeline showing each pass (`Pass 1 · 0x00`, `Pass 2 · 0xFF`, `Pass 3 · Random data`) with completed green check / active blue ring / waiting hollow circle, per-pass progress bar, and live written/read-back/mismatch line.
     - Bottom 4-column telemetry grid: `Elapsed`, `Remaining (est.)`, `Throughput`, `Current offset`.
     - Footer: `"Keep this PC on and the drive connected."` + **Cancel Wipe** button (clicking prompts a brief inline/modal confirmation before cancelling between chunks).
   - **For Device-Native Sanitize (SSD/NVMe):** *(agent call for adapting `1g` to single-step firmware command)*
     - Single timeline node (`Device-native sanitize · Windows IOCTL_STORAGE_REINITIALIZE_MEDIA`) showing active state (`Command submitted to drive firmware`), elapsed time, and explicit notice that firmware sanitization cannot be safely interrupted once submitted; **Cancel Wipe** is disabled with an explanatory note once the IOCTL is in flight.

7. **Result (`1i`–`1k`)**
   - Status pill + headline:
     - `Completed` (green pill `#E2F3D9`): all passes/command finished and verification checks passed.
     - `Failed` (orange pill `#E35205`): read-back mismatch, write/read error, pre-wipe authorization failure, or sanitize rejection.
     - `Inconclusive` (yellow pill `#FFB81C`): device disconnect, user cancellation mid-wipe, or post-submission interruption where final drive state cannot be established.
   - Summary paragraph, key-value facts grid (`Method`, `Started`, `Ended`/`Stopped`, `Passes`/`Command`, `Read-back mismatches`, `Errors`), and `VERIFICATION SCOPE` section stating exact LBA range verified and explicitly noting that remapped sectors and host-protected areas are outside host-visible verification.
   - Buttons: **View Report** (secondary) and **Done** (primary, returns to `Target` and triggers a fresh rescan).

8. **Wipe Report (`1l`)**
   - Header: `Wipe report` + monospace suggested filename `cleanslate-YYYYMMDD-HHMMSS.txt`.
   - Scrollable monospace key-value report preview matching the exported plain-text file verbatim.
   - Footer note: `"The report records the drive serial number so the wipe can be matched to the asset."`
   - Buttons: **Back to Result** (or **Done**), **Copy** (copies full report to clipboard with brief "Copied" confirmation), **Save Report…** (opens native Windows Save File dialog via Wails runtime defaulting to `cleanslate-YYYYMMDD-HHMMSS.txt`).

---

## 6. Backend Architecture & Package Design

All Go code lives inside `cleanslate/` using standard Go module layout:

```text
cleanslate/
├── main.go                       # Wails v2 entry point + //go:embed frontend
├── wails.json                    # Wails metadata (no frontend build command)
├── go.mod / go.sum
├── build/windows/
│   └── cleanslate.exe.manifest   # asInvoker, PerMonitorV2 DPI, Win11 supportedOS
├── frontend/                     # Embedded static UI (zero build step)
│   ├── index.html
│   ├── styles/
│   │   ├── colors_and_type.css   # Stratix design tokens + @font-face
│   │   └── app.css               # Screen layouts & states
│   ├── fonts/                    # Ubuntu & Ubuntu Mono .ttf files
│   └── app.js                    # State machine + Wails RPC/event client
└── internal/
    ├── platform/                 # Elevation, UAC relaunch, host/OS/CPU check
    ├── discovery/                # Physical drive enumeration & capability probe
    ├── systemguard/              # Protected volume/disk detection (fail-closed)
    ├── targetguard/              # Pre-wipe revalidation & handle authorization
    ├── volumecontrol/            # Volume GUID extent mapping, lock & dismount
    ├── wipeengine/               # HDD unbuffered overwrite & Win11 native sanitize
    ├── reporting/                # WipeReport model & deterministic .txt formatter
    └── gui/                      # Wails App struct bridging frontend <-> engine
```

### 6.1 `internal/platform`
- `IsElevated() (bool, error)`: opens current process token (`windows.OpenCurrentProcessToken`) and checks `TokenElevation`.
- `RelaunchElevated() error`: resolves `os.Executable()` and calls `windows.ShellExecute(0, "runas", exePath, "", workDir, windows.SW_SHOWNORMAL)`.
- `GetHostInfo() HostInfo`: reads Windows build number (`RtlGetVersion` — ensures Windows 11 build ≥ 22000) and CPU vendor string (CPUID / registry `CentralProcessor\0\VendorIdentifier` for `AuthenticAMD`). If run on Windows < 11 or non-AMD hardware, surfaces a clear compatibility warning banner *(agent call: warn prominently on non-AMD x64 Windows 11, hard-block on Windows < 11)*.

### 6.2 `internal/discovery`
Combines Windows Storage WMI (`root\Microsoft\Windows\Storage` via pure-Go `github.com/go-ole/go-ole` COM/WMI — zero CGO, zero PowerShell subprocesses *(agent call)*) with direct Win32 device IOCTLs (`CreateFileW` read-only metadata handle with `dwDesiredAccess = 0` or `FILE_READ_ATTRIBUTES` / `GENERIC_READ`):
- **From `MSFT_PhysicalDisk` & `MSFT_Disk`:** `DeviceId` (disk number), `FriendlyName`/`Model`, `SerialNumber`, `UniqueId`, `Size`, `BusType` (SATA, NVMe, USB, RAID, SAS, Storage Spaces, etc.), `MediaType` (`3` = HDD, `4` = SSD, `5` = SCM, `0` = Unspecified/Unknown), `SpindleSpeed`, `PartitionStyle`, `IsSystem`, `IsBoot`, `IsOffline`, `IsReadOnly`, `OperationalStatus`.
- **From Win32 IOCTLs on `\\.\PHYSICALDRIVE<n>`:**
  - `IOCTL_DISK_GET_LENGTH_INFO` → authoritative `CapacityBytes`.
  - `IOCTL_DISK_GET_DRIVE_GEOMETRY_EX` & `IOCTL_STORAGE_QUERY_PROPERTY` (`StorageAccessAlignmentProperty`) → `LogicalSectorBytes` and `PhysicalSectorBytes`.
  - `IOCTL_STORAGE_QUERY_PROPERTY` (`StorageDeviceProperty`) → cross-check vendor/product/serial/bus directly from the kernel storage stack.
  - `IOCTL_STORAGE_QUERY_PROPERTY` (`StorageDeviceProtocolSpecificProperty`) → read-only NVMe Identify Controller (`SANICAP`) and ATA Identify Device (Word 217 nominal rotation rate, Word 59 Sanitize Feature Set).
- **Media-Type Classification Truth Table (HDD vs. SSD/NVMe vs. Unknown)** *(agent call settling USB-bridge ambiguity)*:
  - **Never** rely on `StorageDeviceSeekPenaltyProperty` (`IncursSeekPenalty == true`) alone on USB devices, because Windows defaults it to `true` even on USB SSDs and USB flash drives.
  - Primary signal: `MSFT_PhysicalDisk.MediaType` (`3` = HDD, `4` = SSD, `5` = SCM, `0` = Unspecified/Unknown) cross-checked against `BusType` (`NVMe` → `NVMe` SSD).
  - Secondary read-only signal when `MediaType == 0 (Unspecified)` (common on USB-to-SATA bridges): query ATA Identify Device **Word 217 (Nominal Media Rotation Rate)** via `StorageDeviceProtocolSpecificProperty` (`ProtocolTypeAta` / SAT).
    - `0x0401`–`0xFFFE` (explicit RPM, e.g., 5400 / 7200) → positively classified as `HDD` (recording RPM).
    - `0x0001` (non-rotating media) → positively classified as `SSD`.
    - `0x0000` (not reported) or query unsupported/failed → stays `Unknown` and **Blocked**.
- **Identity Stability Rules:**
  - A drive's `StableIdentity` consists of normalized `(SerialNumber, UniqueID, Model, CapacityBytes, BusType, MediaType)`.
  - If **both** `SerialNumber` and `UniqueID` are empty/whitespace, or if WMI and IOCTL capacity/identity disagree materially, mark drive **Blocked** (cannot safely re-identify before destructive write).
  - If `MediaType` is `Unknown` or `SCM`, mark drive **Blocked** (never default to HDD overwrite).
- **USB Bridge Identification:**
  - For USB bus drives (`BusType == USB`), parse PnP/Device Instance ID (`VID_xxxx&PID_xxxx`) where available to display bridge info (as in mockup `1d`), and never assume sanitize passthrough unless the read-only protocol probe affirmatively reports support.
- **Native Sanitize Capability Probe (confirmed by user):**
  - Only enabled for positively identified `NVMe` or `SSD` drives:
    - **NVMe:** Query Identify Controller via `StorageDeviceProtocolSpecificProperty` (`ProtocolTypeNvme`, `NVMeDataTypeIdentify`, CNS `0x01`) and inspect `SANICAP` (bytes 328–331): Bit 0 = Crypto Erase, Bit 1 = Block Erase, Bit 2 = Overwrite. Eligible when at least one sanitize capability bit is set (or Windows reports sanitize support).
    - **SATA SSD:** Query ATA Identify Device via `StorageDeviceProtocolSpecificProperty` (`ProtocolTypeAta`) and inspect **Word 59** (Sanitize Feature Set, bit 12 = Sanitize supported; bits 13/14/15 = Crypto Scramble / Overwrite / Block Erase). Eligible to attempt Windows `IOCTL_STORAGE_REINITIALIZE_MEDIA` when Word 59 bit 12 is set, with clear UI/report disclosure that the Windows storage driver may still reject the IOCTL at runtime.
    - If unsupported, unreadable, or blocked behind a non-passthrough USB bridge, `NativeSanitizeSupported = false` with an explicit reason string.

### 6.3 `internal/systemguard` (Fail-Closed Topology & Protection)
Runs on every scan and again during pre-wipe authorization. **Scope (confirmed by user): protect the running Windows host's active disks only** — retired Windows drives pulled from another PC and attached via SATA or USB are NOT blocked solely for containing foreign EFI/Recovery partitions (though any detected EFI/Recovery/OS partitions on an eligible target are listed clearly in the Target view and Confirm warning).

1. Enumerates **all** volumes via `FindFirstVolumeW` / `FindNextVolumeW` (including unmounted EFI, System Reserved, and Recovery volumes).
2. For each volume GUID, queries `IOCTL_VOLUME_GET_VOLUME_DISK_EXTENTS` to collect every `DiskNumber` backing that volume.
   - If volume enumeration fails or any fixed-disk volume returns an unexpected error (excluding benign empty-removable/optical `ERROR_NOT_READY` / `ERROR_INVALID_FUNCTION`, which are explicitly classified and logged), mark topology **Unresolved** and fail closed across all disks.
   - Any volume with `NumberOfDiskExtents > 1` marks **all** participating physical disks as Protected/Blocked (`Spanned or multi-disk volume`).
3. Identifies and protects every physical disk backing any of the **running host's active** system storage:
   - Running Windows OS volume (`GetSystemWindowsDirectoryW` → volume GUID → disk extents) and any disk where `MSFT_Disk.IsSystem == true` or `MSFT_Disk.IsBoot == true`.
   - Active boot / EFI System Partition (resolved via `HKLM\SYSTEM\CurrentControlSet\Control\SystemStartOptions` / firmware boot device `SystemPartition` in `HKLM\SYSTEM\Setup` or `NtQuerySystemInformation(SystemBootEnvironmentInformation)` / `MSFT_Partition` on `IsBoot`/`IsSystem` disk, plus active BCD device).
   - Active Windows Recovery Environment partition (resolved from active WinRE configuration `ReAgent.xml` / BCD recovery entry, mapped to its backing disk).
   - Active pagefiles (parsed from `HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Memory Management\ExistingPageFiles` → backing volume extents).
   - Active hibernation file (`hiberfil.sys` on active OS/boot volume) and configured crash-dump target (`HKLM\SYSTEM\CurrentControlSet\Control\CrashControl\DumpFile` → backing volume extents).
   - Dynamic disks (`MSFT_Disk` / LDM), Storage Spaces pools (`MSFT_StoragePool` / `BusType == Spaces`), or hardware/software RAID arrays whose complete member mapping cannot be safely resolved.
   - Read-only or offline disks that cannot be opened for exclusive write.

### 6.4 `internal/volumecontrol` & `internal/targetguard`
- **Confirm Step (`1f`) Pre-Flight vs. Execution Lock Timing** *(agent call)*:
  - During `RunSafetyChecks` (entering `1f`), Clean Slate re-enumerates drives, verifies stable identity, opens the target handle read-only to verify handle identity/size, re-runs `systemguard`, and performs a **probe lock/unlock** (or locks and holds target volumes while on `1f`, releasing immediately if the operator clicks **Back** or closes the window). Holding the volume lock while on `1f` matches mockup `1f`'s check `"Target volumes locked and dismounted"` literally and guarantees no process re-opens a file on `D:` between `Run Safety Checks` and `Wipe Drive`.
  - Immediately when the operator clicks **Wipe Drive**, `targetguard.AuthorizeAndOpen()` executes the full check chain a second time inside the operation layer (independent of UI state):
    1. Re-enumerate drives and re-run `systemguard`.
    2. Match `StableIdentity` against the user-confirmed target snapshot (not relying on `DiskNumber` alone).
    3. Verify confirmation payload matches exact `Model`, `CapacityBytes`, and `Serial`/`UniqueID`.
    4. Ensure target volumes remain locked & dismounted (or lock + dismount + re-lock all volumes mapped to target via `FSCTL_LOCK_VOLUME` → `FSCTL_DISMOUNT_VOLUME` → `FSCTL_LOCK_VOLUME`, keeping all volume handles open until wipe ends).
    5. Open the physical drive handle for destructive I/O (`CreateFileW` with `GENERIC_READ | GENERIC_WRITE`, share mode `0` or `FILE_SHARE_READ | FILE_SHARE_WRITE` only if required by Windows after volume dismount — prefer exclusive `0`, fallback documented/tested on Win11).
    6. Query `IOCTL_STORAGE_QUERY_PROPERTY` and `IOCTL_DISK_GET_LENGTH_INFO` directly on the **opened destructive handle** and verify identity and exact byte capacity match before writing byte 0.

### 6.5 `internal/wipeengine`

#### HDD Overwrite Path (Level 1 & Level 2)
- Guard: rejects any drive where `MediaType != HDD` or `Eligibility != EligibleOverwrite`.
- Handle flags: `FILE_FLAG_NO_BUFFERING | FILE_FLAG_WRITE_THROUGH` (plus `FSCTL_ALLOW_EXTENDED_DASD_IO` where applicable).
- Buffer allocation: two `1 MiB` (`1,048,576` bytes) buffers allocated via `windows.VirtualAlloc` (guaranteed 4 KiB page-aligned, satisfying any 512B or 4096B sector alignment requirement) and deterministically released via `windows.VirtualFree`.
- Chunk loop across `[0, CapacityBytes)` in steps of `chunkSize = min(1 MiB, remainingBytes)`:
  - Assert `chunkSize % LogicalSectorBytes == 0` (fail immediately if misaligned).
  - Prepare write buffer:
    - `0x00` pass: zeroed buffer.
    - `0xFF` pass: `0xFF`-filled buffer.
    - Random pass: `io.ReadFull(crypto/rand.Reader, writeBuf[:chunkSize])`. Any error aborts as `Failed`.
  - Seek to `offset` (`SetFilePointerEx`), write `chunkSize` bytes (`WriteFile`), verify `bytesWritten == chunkSize`.
  - Call `FlushFileBuffers(handle)`.
  - Seek back to `offset` (`SetFilePointerEx`), read `chunkSize` bytes into `verifyBuf` (`ReadFile` on unbuffered handle), verify `bytesRead == chunkSize`.
  - Compare `bytes.Equal(writeBuf[:chunkSize], verifyBuf[:chunkSize])`. On first mismatch, compute exact failing byte offset and LBA (`offset / LogicalSectorBytes`), stop immediately, and record `Failed`.
  - Check `ctx.Err()` between chunks: if cancelled, stop cleanly, close handle, release volume locks, and record `Inconclusive` with exact last verified offset/chunk.
  - On I/O errors: classify `ERROR_DEVICE_NOT_CONNECTED`, `ERROR_NO_SUCH_DEVICE`, `ERROR_BAD_UNIT`, or `ERROR_DEV_NOT_EXIST` as `Inconclusive` (disconnect); classify write/verify/CRC/media errors as `Failed`.
- Progress telemetry emitted at ≤ 4 Hz (every 250 ms) plus on every pass transition: pass index/total, bytes written, bytes verified, mismatch count, rolling throughput (MB/s over last 10 s window), elapsed duration, estimated remaining duration, current byte offset.

#### SSD/NVMe Device-Native Sanitize Path
- Guard: rejects any drive where `MediaType` is not `SSD`/`NVMe` or `NativeSanitizeSupported == false`. Never falls back to overwrite.
- **NVMe execution:** Calls `DeviceIoControl` with `IOCTL_STORAGE_REINITIALIZE_MEDIA` and a `STORAGE_REINITIALIZE_MEDIA` input buffer using the confirmed method precedence:
  1. `StorageSanitizeMethodBlockErase` (if `SANICAP` bit 1 set)
  2. `StorageSanitizeMethodCryptoErase` (if `SANICAP` bit 0 set)
  3. `StorageSanitizeMethodDefault` (fallback when Windows should choose)
  - Sets `DisallowUnrestrictedSanitizeExit = false` *(agent call — avoids leaving consumer NVMe drives bricked/stuck in restricted failure mode on unexpected power loss)* and `TimeoutInSeconds = 3600` *(agent call — 60 minutes, covering multi-TB Block Erase operations; records exact method and timeout in the wipe report)*.
- **SATA SSD execution:** Calls `DeviceIoControl` with `IOCTL_STORAGE_REINITIALIZE_MEDIA` and a `NULL` input buffer (per Microsoft Windows documentation for non-NVMe media). If the Windows storage driver rejects the call (e.g., `ERROR_NOT_SUPPORTED` or `ERROR_INVALID_FUNCTION`), stops immediately and reports `Failed` with the exact error code—never falling back to overwrite.
- Because `IOCTL_STORAGE_REINITIALIZE_MEDIA` is synchronous/device-managed once accepted by firmware:
  - UI clearly notes the command cannot be safely interrupted once submitted.
  - On success return: status `Completed`; verification scope explicitly states which Windows IOCTL / `STORAGE_SANITIZE_METHOD` returned success from the storage stack, and per Microsoft documentation, completion does not independently prove every physical cell is unrecoverable.
  - On unsupported/rejected/error return: status `Failed` with exact Win32 error code and message.
  - On disconnect/timeout/unexpected interruption after submission: status `Inconclusive`.

### 6.6 `internal/reporting`
- Deterministic plain-text report matching mockup `1l` (fixed aligned key-value columns, LF/CRLF Windows-friendly text):
  - `Outcome` (`COMPLETED` | `FAILED` | `INCONCLUSIVE`)
  - `Report created` (local timestamp with timezone offset)
  - `Target model`, `Serial`, `Unique ID` (if distinct), `Capacity` (exact bytes + human-readable), `Bus / media`, `Device path`
  - `Method`, per-pass details (`Pass 1`, `Pass 2`, `Pass 3`) or native sanitize command detail
  - `Started`, `Ended` / `Stopped`, `Duration`, `Progress reached`, `Errors`
  - `Verification scope` (exact LBA range verified or Windows IOCTL scope + explicit statement that remapped and host-protected areas were not independently verified + non-certification disclaimer for Level 2)
  - `Host` (`Windows 11 x64, AMD` or actual detected OS/CPU), `Tool version` (`Clean Slate 1.0.0`)
- Default filename: `cleanslate-YYYYMMDD-HHMMSS.txt`.

---

## 7. Decisions Left to the Builder (Summary of Agent Calls)

These engineering details are settled in this design for your review; tell me if you want any changed:
1. **Project folder:** Place the new Go project in `C:\code\Clean Slate\cleanslate\` alongside `goWipeMe\` and the `.zip` archives.
2. **Manifest elevation:** Use `asInvoker` manifest so non-elevated launch renders Screen `1a` and relaunches elevated via UAC on user click.
3. **WMI access:** Query `root\Microsoft\Windows\Storage` in pure Go via `github.com/go-ole/go-ole` COM bindings (no PowerShell subprocesses, no CGO).
4. **Volume lock timing on `1f`:** Lock & dismount target volumes during `Run Safety Checks` so Check #5 is genuinely verified on Screen `1f`, releasing locks cleanly if the operator clicks **Back** or closes the app; re-verify everything again on **Wipe Drive**.
5. **Native sanitize progress UI:** Reuse the `1g` timeline layout with a single firmware-command stage and disabled **Cancel Wipe** once the IOCTL is submitted.
6. **Non-AMD / OS check:** Hard-block execution on Windows versions older than Windows 11 (build < 22000); display a clear banner warning if run on a non-AMD x64 CPU on Windows 11.
7. **Window close guard:** Intercept window close while a wipe is running to prevent accidental termination.
8. **USB-to-SATA media-type confirmation:** Never trust `IncursSeekPenalty` alone on USB (Windows defaults it to `true` even for USB SSDs/flash drives); when `MSFT_PhysicalDisk.MediaType == Unspecified (0)`, allow positive HDD/SSD classification only via read-only ATA Identify Word 217 (explicit RPM `0x0401`–`0xFFFE` → HDD, `0x0001` → SSD), staying strictly `Unknown`/Blocked otherwise.
9. **NVMe sanitize flags & timeout:** Set `TimeoutInSeconds = 3600` (60 min) and `DisallowUnrestrictedSanitizeExit = false` on `STORAGE_REINITIALIZE_MEDIA` so large NVMe Block Erases don't prematurely time out and unexpected power loss doesn't trap drives in restricted exit mode.

---

## 8. Verification & Testing Strategy

### Automated Unit & Integration Tests (No Real Disks Touched)
Every package in `internal/` depends on narrow Go interfaces (`DiskProber`, `VolumeEnumerator`, `RawDisk`, `Clock`, `RandReader`) so `go test ./...` runs safely in CI and on developer machines covering:
- **Discovery:** HDD vs. SSD vs. NVMe vs. Unknown/SCM classification; missing serial/unique ID blocking; WMI vs. IOCTL identity mismatch blocking; USB bridge VID/PID parsing.
- **SystemGuard:** Windows OS disk, EFI/boot partition on separate disk, recovery partition, pagefile on secondary drive, multi-disk spanned volume, dynamic/Storage Spaces disk, and partial/failed volume enumeration (fail-closed across all disks).
- **TargetGuard:** Reordered `PHYSICALDRIVE` index detection, capacity drift, serial mismatch on opened handle, confirmation payload mismatch.
- **VolumeControl:** Multi-volume lock/dismount ordering, abort on lock failure, handle cleanup on error or cancel.
- **WipeEngine:** Exact Level 1 (`0x00`) and Level 2 (`0x00`/`0xFF`/`crypto/rand`) byte verification over in-memory sector-aligned fake disks; non-1 MiB-multiple drive capacity tail chunk; misaligned sector rejection; short write/read handling; mid-pass read-back mismatch (exact LBA reported, `Failed`); disconnect error (`Inconclusive`); mid-pass cancellation (`Inconclusive`); SSD overwrite refusal; native sanitize success/failure/disconnect with zero fallback to overwrite.
- **Reporting:** Deterministic plain-text formatting for all three outcomes and all methods.

### Manual Disposable-Hardware Validation Matrix (Pre-Release Gate)
Before treating Release 1 as production-ready, run against disposable hardware on Windows 11 AMD x64:
1. Internal SATA HDD (Level 1 + Level 2 + mid-wipe cancel).
2. USB-to-SATA HDD enclosure (identity stability, unplug-mid-wipe `Inconclusive` test).
3. Internal NVMe SSD (capability probe + `IOCTL_STORAGE_REINITIALIZE_MEDIA`).
4. USB-to-NVMe enclosure (verify bridge behavior; confirm unsupported sanitize stops cleanly without fallback).
5. Negative tests on live system disk, disk with pagefile, and unidentifiable USB flash/bridge device (verify blocked in UI and refused in operation layer).

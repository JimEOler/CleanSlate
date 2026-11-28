# Clean Slate

Clean Slate is a standalone Windows 11 x64 desktop disk-wiping utility written in Go (`CGO_ENABLED=0`) and Wails v2. It targets secondary internal or external hard drives (full read-back verified overwrite) and positively identified SSD/NVMe drives (hardware device-native sanitize).

## Target Platform & Requirements

- **OS:** Windows 11 x64 (`GOOS=windows`, `GOARCH=amd64`, Windows build `22000` or later).
- **Hardware focus:** AMD x64 hosts (non-AMD hosts display a non-blocking warning banner and record CPU vendor in the wipe report).
- **Privileges:** Administrator elevation is required to enumerate raw drives, lock volumes, and open `\\.\PHYSICALDRIVE*` handles. Non-elevated instances open a UAC relaunch gate without enumerating drives.
- **Build toolchain:**
  - Go **1.27+** (`CGO_ENABLED=0`, zero CGo dependencies)
  - WebView2 Runtime (present on Windows 11)
  - Node.js (optional, for running frontend state tests)

## Safety Architecture

Clean Slate is strictly **fail-closed** across discovery, host protection, pre-flight locking, and destructive I/O:

1. **Positive media & identity classification (`internal/discovery`):**
   - Overwrite (`0x00` / `0xFF` / `crypto/rand` with full read-back comparison) is restricted to confirmed magnetic `HDD` media.
   - `SSD` and `NVMe` media require confirmed firmware sanitize capability (`SANICAP` on NVMe; ATA Identify Word 59 bit 12 on SATA SSD) via `IOCTL_STORAGE_REINITIALIZE_MEDIA`. Overwrite fallback on SSD/NVMe is prohibited.
   - Drives with missing or conflicting serial/VPD Page 0x83 unique IDs, conflicting WMI vs IOCTL capacity, unknown media, Storage Class Memory (`SCM`), Storage Spaces, or hardware/firmware `RAID` (`BusType == 8`) are blocked.
2. **Host topology protection (`internal/systemguard`):**
   - Protects the active OS drive, boot/EFI system partition, active WinRE partition (`ReAgent.xml`), active pagefiles, `hiberfil.sys`, crash dump targets, spanned/multi-disk volumes, dynamic disks (LDM), clustered disks, Storage Spaces pools, and `RAID` arrays.
   - Any unresolvable non-optical volume extent, volume enumeration error, or unmapped active WinRE entry triggers a global fail-closed block.
   - Inactive/foreign OS partitions (e.g., a retired Windows disk connected as a secondary drive) remain selectable with explicit warning metadata.
3. **Pre-flight checks & operation-layer authorization (`internal/targetguard`):**
   - Matches targets by `StableIdentity` (serial / VPD 0x83 unique ID, model, capacity, bus, media) — never stale `DiskNumber`.
   - Pre-flight locks and dismounts target volumes (`FSCTL_LOCK_VOLUME` + `FSCTL_DISMOUNT_VOLUME`) via a tracked `VolumeLease`, and `AuthorizeAndOpen` independently re-verifies confirmation, topology protection, volume locks, and opened handle identity before any destructive write or sanitize IOCTL.
4. **Window close & audit reporting (`internal/gui`, `internal/reporting`):**
   - Window termination (`X`) is blocked while a wipe is active, emitting `wipe:close-blocked` to guide the operator inline.
   - Generates deterministic CRLF plain-text wipe reports recording serial/unique ID, capacity, pass states, failure offset/LBA (on mismatch/error), and explicit verification scope disclaimers.

## Build & Test Commands

Run commands from the `cleanslate` directory in PowerShell:

### Run Unit Tests & Vet

```powershell
$env:CGO_ENABLED = "0"
$env:GOOS = "windows"
$env:GOARCH = "amd64"

go vet -tags desktop,production ./...
go test -count=1 ./internal/...
node --test tests/frontend_state_test.mjs
```

### Generate Windows Resources & Build Standalone Binary

```powershell
$env:CGO_ENABLED = "0"
$env:GOOS = "windows"
$env:GOARCH = "amd64"

go run github.com/tc-hib/go-winres@v0.3.3 make --in winres/winres.json --arch amd64
go build -tags desktop,production -ldflags "-H windowsgui -s -w" -trimpath -o build/bin/cleanslate.exe .
```

The standalone executable is written to `build/bin/cleanslate.exe`.

## Manual Disposable-Hardware Validation Checklist

Before wiping production or customer hardware, verify every scenario on disposable test drives:

- [ ] **Elevation Gate:** Launch `cleanslate.exe` un-elevated; confirm the Administrator gate appears without enumerating disks, and clicking **Restart as Administrator** triggers UAC and opens the drive list.
- [ ] **Active Host Protection:** Confirm the active OS, EFI/boot, WinRE, pagefile, hibernation, dump-target, spanned, dynamic (LDM), Storage Spaces, and `RAID` disks are marked **Protected** or **Blocked** and cannot advance to method selection.
- [ ] **USB / Unknown Media Fail-Closed:** Connect a USB bridge that hides media rotation or serial/unique ID and confirm it stays **Blocked**.
- [ ] **Retired Foreign OS Drive:** Connect a retired secondary Windows disk; confirm it shows **Inactive / foreign OS partitions detected** warning metadata and requires explicit confirmation on Screen 1f before wiping.
- [ ] **HDD Level 1 & Level 2 Overwrite:** Run Level 1 (`0x00`) and Level 2 (`0x00`, `0xFF`, `crypto/rand`) on a disposable HDD; verify smooth progress updates without button focus loss, full read-back verification, and `COMPLETED` outcome.
- [ ] **Cancel & Close Guard During Overwrite:** Click window close (`X`) during an active overwrite; verify close is blocked and the inline cancel confirmation bar opens. Confirm **Stop Wipe** leaves the result `INCONCLUSIVE` with `LastVerifiedOffset` recorded and releases volume locks.
- [ ] **Disconnect Mid-Wipe:** Unplug a disposable external HDD mid-wipe; confirm outcome is `INCONCLUSIVE` (no crash, volume lease cleaned up).
- [ ] **NVMe / SATA Native Sanitize:** Run device-native sanitize on a disposable NVMe or SATA SSD; verify `Cancel Wipe` is disabled, `X` close shows a calm firmware notice without interrupting, and any driver rejection stops as `FAILED` with **zero overwrite fallback**.
- [ ] **Report Export:** Verify **Copy** and **Save Report...** produce valid CRLF `.txt` reports containing hardware serial/unique ID, exact verification scope, and Microsoft `IOCTL_STORAGE_REINITIALIZE_MEDIA` / HPA-remapped sector disclaimers.

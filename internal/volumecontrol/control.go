// Package volumecontrol enumerates Windows volume disk extents, fails closed on
// unresolved mappings, and acquires rollback-safe exclusive volume locks and dismounts.
package volumecontrol

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"cleanslate/internal/systemguard"
)

const (
	defaultLockRetryAttempts = 3
	defaultLockRetryDelay    = 150 * time.Millisecond
)

// VolumeHandle represents an opened read/write Windows volume handle capable of
// exclusive FSCTL locking and dismounting.
type VolumeHandle interface {
	Lock() error
	Dismount() error
	Close() error
}

// VolumeAPI abstracts Windows volume extent enumeration and read/write volume opens.
type VolumeAPI interface {
	ListVolumeExtents() ([]systemguard.VolumeExtent, error)
	OpenVolumeRW(guid string) (VolumeHandle, error)
}

// VolumeLease holds open locked/dismounted volume handles for a target disk
// until Release is called. Release is idempotent and concurrency-safe.
type VolumeLease struct {
	DiskNumber    uint32
	LockedVolumes []string

	mu       sync.Mutex
	released bool
	handles  []VolumeHandle
}

// IsReleased reports whether the lease is nil or has already been released.
func (l *VolumeLease) IsReleased() bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.released
}

// Release closes all held volume handles and releases the OS locks.
// Calling Release multiple times or concurrently is safe and idempotent.
func (l *VolumeLease) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	if l.released {
		l.mu.Unlock()
		return nil
	}
	l.released = true
	handles := l.handles
	l.handles = nil
	l.mu.Unlock()

	return closeHandlesReverse(handles)
}

// Manager coordinates fail-closed volume lock and dismount operations for a physical disk.
type Manager struct {
	api          VolumeAPI
	lockAttempts int
	retryDelay   time.Duration
	sleepFn      func(time.Duration)
}

// NewManager constructs a Manager using the supplied VolumeAPI.
func NewManager(api VolumeAPI) *Manager {
	return &Manager{
		api:          api,
		lockAttempts: defaultLockRetryAttempts,
		retryDelay:   defaultLockRetryDelay,
		sleepFn:      time.Sleep,
	}
}

// LockAndDismount verifies all system volume extents fail-closed, then locks and
// dismounts every volume residing on diskNumber (falling back to forced dismount
// followed by a fresh lock+dismount if a background process holds an open handle).
// If any volume fails to open, lock, or dismount, all previously acquired handles
// are closed immediately before returning an error.
func (m *Manager) LockAndDismount(diskNumber uint32) (*VolumeLease, error) {
	if m == nil || m.api == nil {
		return nil, errors.New("volume control manager is not configured")
	}

	extents, err := m.api.ListVolumeExtents()
	if err != nil {
		return nil, fmt.Errorf("list volume extents: %w", err)
	}

	targets, err := collectTargetExtents(diskNumber, extents)
	if err != nil {
		return nil, err
	}

	if len(targets) == 0 {
		return &VolumeLease{
			DiskNumber:    diskNumber,
			LockedVolumes: make([]string, 0),
		}, nil
	}

	handles := make([]VolumeHandle, 0, len(targets))
	lockedGUIDs := make([]string, 0, len(targets))

	rollback := func(cause error) error {
		if closeErr := closeHandlesReverse(handles); closeErr != nil {
			return errors.Join(cause, fmt.Errorf("rollback volume handles: %w", closeErr))
		}
		return cause
	}

	for _, ext := range targets {
		label := extentLabel(ext)
		h, lockErr := m.lockAndDismountVolume(ext.VolumeGUID, label)
		if lockErr != nil {
			if h != nil {
				handles = append(handles, h)
			}
			return nil, rollback(lockErr)
		}
		handles = append(handles, h)
		lockedGUIDs = append(lockedGUIDs, ext.VolumeGUID)
	}

	return &VolumeLease{
		DiskNumber:    diskNumber,
		LockedVolumes: lockedGUIDs,
		handles:       handles,
	}, nil
}

func collectTargetExtents(diskNumber uint32, extents []systemguard.VolumeExtent) ([]systemguard.VolumeExtent, error) {
	var targets []systemguard.VolumeExtent
	seenGUIDs := make(map[string]struct{})

	for _, ext := range extents {
		if !ext.BenignNonDisk && (ext.Err != nil || len(ext.DiskNumbers) == 0) {
			return nil, fmt.Errorf("unresolved volume extent %s: %s", extentLabel(ext), extentFailureDetail(ext))
		}
		if ext.BenignNonDisk || !containsDiskNumber(ext.DiskNumbers, diskNumber) {
			continue
		}

		normGUID := normalizeVolumeKey(ext.VolumeGUID)
		if normGUID == "" {
			return nil, fmt.Errorf("volume %s on disk %d has empty volume GUID", extentLabel(ext), diskNumber)
		}
		if _, dup := seenGUIDs[normGUID]; dup {
			continue
		}
		seenGUIDs[normGUID] = struct{}{}
		targets = append(targets, ext)
	}

	return targets, nil
}

func (m *Manager) lockAndDismountVolume(guid string, label string) (VolumeHandle, error) {
	attempts := m.lockAttempts
	if attempts <= 0 {
		attempts = defaultLockRetryAttempts
	}
	delay := m.retryDelay
	sleep := m.sleepFn
	if sleep == nil {
		sleep = time.Sleep
	}

	h, openErr := m.api.OpenVolumeRW(guid)
	if openErr != nil {
		return h, fmt.Errorf("open volume %s for read/write: %w", label, openErr)
	}
	if h == nil {
		return nil, fmt.Errorf("open volume %s returned nil handle", label)
	}

	// Fast path: politely acquire FSCTL_LOCK_VOLUME (with short retries for transient
	// Explorer/Defender scans). Once locked, issue FSCTL_DISMOUNT_VOLUME once and keep
	// the handle open — do NOT call FSCTL_LOCK_VOLUME a second time on the same already-locked
	// handle, which FAT32/Windows rejects with ERROR_ACCESS_DENIED.
	if lockErr := tryLockWithRetries(h, attempts, delay, sleep); lockErr == nil {
		if dismountErr := h.Dismount(); dismountErr != nil {
			return h, fmt.Errorf("dismount volume %s: %w", label, dismountErr)
		}
		return h, nil
	} else {
		// Recovery path for busy non-system volumes (e.g., Explorer, Search Indexing, or
		// antivirus holding an open handle on a USB thumb drive): force FSCTL_DISMOUNT_VOLUME
		// to invalidate background handles, close the dismounted handle, then immediately
		// reopen and acquire a fresh exclusive FSCTL_LOCK_VOLUME + FSCTL_DISMOUNT_VOLUME.
		if dismountErr := h.Dismount(); dismountErr != nil {
			return h, fmt.Errorf(
				"volume %s is in use by another program or Windows service (close File Explorer windows, terminals, or apps using this drive and retry): lock failed (%w); forced dismount failed (%v)",
				label, lockErr, dismountErr,
			)
		}
		if closeErr := h.Close(); closeErr != nil {
			return nil, fmt.Errorf("close dismounted handle for volume %s before re-locking: %w", label, closeErr)
		}

		h2, openErr2 := m.api.OpenVolumeRW(guid)
		if openErr2 != nil {
			return h2, fmt.Errorf("reopen volume %s after forced dismount: %w", label, openErr2)
		}
		if h2 == nil {
			return nil, fmt.Errorf("reopen volume %s after forced dismount returned nil handle", label)
		}

		if lockErr2 := tryLockWithRetries(h2, attempts, delay, sleep); lockErr2 != nil {
			return h2, fmt.Errorf(
				"volume %s is in use by another program or Windows service (close File Explorer windows, terminals, or apps using this drive and retry): %w",
				label, lockErr2,
			)
		}
		if dismountErr2 := h2.Dismount(); dismountErr2 != nil {
			return h2, fmt.Errorf("dismount re-locked volume %s: %w", label, dismountErr2)
		}
		return h2, nil
	}
}

func tryLockWithRetries(h VolumeHandle, attempts int, delay time.Duration, sleep func(time.Duration)) error {
	var lastErr error
	for i := 0; i < attempts; i++ {
		if err := h.Lock(); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if i+1 < attempts && delay > 0 && sleep != nil {
			sleep(delay)
		}
	}
	return lastErr
}

func closeHandlesReverse(handles []VolumeHandle) error {
	var errs []error
	for i := len(handles) - 1; i >= 0; i-- {
		if handles[i] == nil {
			continue
		}
		if err := handles[i].Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func containsDiskNumber(disks []uint32, target uint32) bool {
	for _, dn := range disks {
		if dn == target {
			return true
		}
	}
	return false
}

func trimVolumeTrailingSlash(guid string) string {
	return strings.TrimRight(strings.TrimSpace(guid), `\`)
}

func normalizeVolumeKey(guid string) string {
	return strings.ToUpper(trimVolumeTrailingSlash(guid))
}

func extentLabel(ext systemguard.VolumeExtent) string {
	if mp := strings.TrimSpace(ext.MountPoint); mp != "" {
		if guid := strings.TrimSpace(ext.VolumeGUID); guid != "" {
			return fmt.Sprintf("%s (%s)", mp, guid)
		}
		return mp
	}
	if guid := strings.TrimSpace(ext.VolumeGUID); guid != "" {
		return guid
	}
	return "unknown volume"
}

func extentFailureDetail(ext systemguard.VolumeExtent) string {
	if ext.Err != nil {
		return ext.Err.Error()
	}
	return "0 physical disk extents"
}

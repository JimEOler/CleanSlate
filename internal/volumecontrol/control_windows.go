//go:build windows

package volumecontrol

import (
	"errors"
	"fmt"
	"sync"

	"cleanslate/internal/systemguard"

	"golang.org/x/sys/windows"
)

const (
	fsctlLockVolume     uint32 = 0x00090018
	fsctlDismountVolume uint32 = 0x00090020
)

type windowsVolumeAPI struct{}

// NewWindowsManager returns a Manager backed by live Windows volume enumeration
// and Win32 FSCTL_LOCK_VOLUME / FSCTL_DISMOUNT_VOLUME device controls.
func NewWindowsManager() *Manager {
	return NewManager(&windowsVolumeAPI{})
}

func (a *windowsVolumeAPI) ListVolumeExtents() ([]systemguard.VolumeExtent, error) {
	return systemguard.EnumerateVolumeExtents()
}

func (a *windowsVolumeAPI) OpenVolumeRW(guid string) (VolumeHandle, error) {
	volPath := trimVolumeTrailingSlash(guid)
	if volPath == "" {
		return nil, errors.New("volume GUID path must not be empty")
	}
	pathPtr, err := windows.UTF16PtrFromString(volPath)
	if err != nil {
		return nil, fmt.Errorf("encode volume path %q: %w", volPath, err)
	}

	handle, err := windows.CreateFile(
		pathPtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		return nil, fmt.Errorf("CreateFile(%s): %w", volPath, err)
	}

	return &windowsVolumeHandle{
		path:   volPath,
		handle: handle,
	}, nil
}

type windowsVolumeHandle struct {
	mu     sync.Mutex
	path   string
	handle windows.Handle
	closed bool
}

func (h *windowsVolumeHandle) Lock() error {
	return h.fsctl(fsctlLockVolume, "FSCTL_LOCK_VOLUME")
}

func (h *windowsVolumeHandle) Dismount() error {
	return h.fsctl(fsctlDismountVolume, "FSCTL_DISMOUNT_VOLUME")
}

func (h *windowsVolumeHandle) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	handle := h.handle
	h.handle = windows.InvalidHandle
	h.mu.Unlock()

	if handle != 0 && handle != windows.InvalidHandle {
		return windows.CloseHandle(handle)
	}
	return nil
}

func (h *windowsVolumeHandle) fsctl(code uint32, opName string) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.closed || h.handle == 0 || h.handle == windows.InvalidHandle {
		return fmt.Errorf("%s on %s: handle is closed", opName, h.path)
	}

	var returned uint32
	if err := windows.DeviceIoControl(h.handle, code, nil, 0, nil, 0, &returned, nil); err != nil {
		return fmt.Errorf("%s on %s: %w", opName, h.path, err)
	}
	return nil
}

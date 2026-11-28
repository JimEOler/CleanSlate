//go:build windows

package platform

import (
	"fmt"
	"os"
	"runtime"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const cpuVendorRegPath = `HARDWARE\DESCRIPTION\System\CentralProcessor\0`

type windowsService struct{}

// NewWindowsService returns a Service backed by Windows APIs.
func NewWindowsService() Service {
	return windowsService{}
}

func (windowsService) IsElevated() (bool, error) {
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return false, fmt.Errorf("open current process token: %w", err)
	}
	defer token.Close()

	return token.IsElevated(), nil
}

func (windowsService) RelaunchElevated() error {
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}

	verb, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return err
	}
	exePtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		return err
	}

	var argsPtr *uint16
	if len(os.Args) > 1 {
		argsPtr, err = windows.UTF16PtrFromString(windows.ComposeCommandLine(os.Args[1:]))
		if err != nil {
			return err
		}
	}

	var cwdPtr *uint16
	if cwd, cwdErr := os.Getwd(); cwdErr == nil && cwd != "" {
		cwdPtr, _ = windows.UTF16PtrFromString(cwd)
	}

	if err := windows.ShellExecute(0, verb, exePtr, argsPtr, cwdPtr, windows.SW_SHOWNORMAL); err != nil {
		return fmt.Errorf("relaunch elevated: %w", err)
	}
	return nil
}

func (windowsService) HostInfo() HostStatus {
	ver := windows.RtlGetVersion()
	var build uint32
	if ver != nil {
		build = ver.BuildNumber
	}

	return EvaluateHost(build, runtime.GOARCH, readCPUVendor())
}

func readCPUVendor() string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, cpuVendorRegPath, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer key.Close()

	vendor, _, err := key.GetStringValue("VendorIdentifier")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(vendor)
}

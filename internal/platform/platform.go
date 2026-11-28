// Package platform detects host OS, CPU, architecture, and UAC elevation state.
package platform

import (
	"fmt"
	"strings"
)

const (
	win11MinBuild uint32 = 22000
	win10MinBuild uint32 = 10240
)

// HostStatus describes the current Windows host capabilities and compatibility status.
type HostStatus struct {
	OSName      string
	Build       uint32
	Arch        string
	CPUVendor   string
	SupportedOS bool
	IsAMD       bool
	Warning     string
	BlockReason string
}

// Service provides host environment queries and UAC elevation helpers.
type Service interface {
	IsElevated() (bool, error)
	RelaunchElevated() error
	HostInfo() HostStatus
}

// EvaluateHost evaluates OS build, CPU architecture, and CPU vendor against Clean Slate requirements.
func EvaluateHost(build uint32, arch string, cpuVendor string) HostStatus {
	vendor := strings.TrimSpace(cpuVendor)
	isWin11 := build >= win11MinBuild
	isX64 := strings.EqualFold(strings.TrimSpace(arch), "amd64")
	isAMD := strings.EqualFold(vendor, "AuthenticAMD")
	supported := isWin11 && isX64

	var blocks []string
	if !isWin11 {
		blocks = append(blocks, fmt.Sprintf("Windows 11 (build %d or later) is required; detected build %d", win11MinBuild, build))
	}
	if !isX64 {
		blocks = append(blocks, fmt.Sprintf("x64 (amd64) architecture is required; detected %q", arch))
	}

	var blockReason string
	if len(blocks) > 0 {
		blockReason = "Unsupported host: " + strings.Join(blocks, "; ") + "."
	}

	var warning string
	if supported && !isAMD {
		vendorLabel := vendor
		if vendorLabel == "" {
			vendorLabel = "unknown"
		}
		warning = fmt.Sprintf("Non-AMD processor detected (%s). Clean Slate is validated on AMD x64 systems; proceed with caution.", vendorLabel)
	}

	return HostStatus{
		OSName:      osNameForBuild(build),
		Build:       build,
		Arch:        arch,
		CPUVendor:   vendor,
		SupportedOS: supported,
		IsAMD:       isAMD,
		Warning:     warning,
		BlockReason: blockReason,
	}
}

func osNameForBuild(build uint32) string {
	switch {
	case build >= win11MinBuild:
		return "Windows 11"
	case build >= win10MinBuild:
		return "Windows 10"
	case build > 0:
		return "Windows (Legacy)"
	default:
		return "Windows (Unknown)"
	}
}

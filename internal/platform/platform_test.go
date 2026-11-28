package platform

import (
	"strings"
	"testing"
)

func TestEvaluateHost_Windows11AMD(t *testing.T) {
	status := EvaluateHost(26100, "amd64", "AuthenticAMD")

	if !status.SupportedOS {
		t.Fatalf("expected SupportedOS=true, got false (BlockReason=%q)", status.BlockReason)
	}
	if !status.IsAMD {
		t.Fatalf("expected IsAMD=true, got false")
	}
	if status.BlockReason != "" {
		t.Fatalf("expected empty BlockReason, got %q", status.BlockReason)
	}
	if status.Warning != "" {
		t.Fatalf("expected empty Warning, got %q", status.Warning)
	}
	if status.Build != 26100 {
		t.Fatalf("expected Build=26100, got %d", status.Build)
	}
	if status.Arch != "amd64" {
		t.Fatalf("expected Arch=%q, got %q", "amd64", status.Arch)
	}
	if status.CPUVendor != "AuthenticAMD" {
		t.Fatalf("expected CPUVendor=%q, got %q", "AuthenticAMD", status.CPUVendor)
	}
	if !strings.Contains(status.OSName, "Windows 11") {
		t.Fatalf("expected OSName to contain %q, got %q", "Windows 11", status.OSName)
	}
}

func TestEvaluateHost_Windows11NonAMDWarns(t *testing.T) {
	status := EvaluateHost(22631, "amd64", "GenuineIntel")

	if !status.SupportedOS {
		t.Fatalf("expected SupportedOS=true, got false (BlockReason=%q)", status.BlockReason)
	}
	if status.IsAMD {
		t.Fatalf("expected IsAMD=false, got true")
	}
	if status.BlockReason != "" {
		t.Fatalf("expected empty BlockReason, got %q", status.BlockReason)
	}
	if status.Warning == "" {
		t.Fatalf("expected non-empty Warning for non-AMD CPU")
	}
}

func TestEvaluateHost_Windows10Blocked(t *testing.T) {
	status := EvaluateHost(19045, "amd64", "AuthenticAMD")

	if status.SupportedOS {
		t.Fatalf("expected SupportedOS=false for Windows 10 build 19045")
	}
	if status.BlockReason == "" {
		t.Fatalf("expected non-empty BlockReason for Windows 10")
	}
	if !strings.Contains(status.BlockReason, "Windows 11") {
		t.Fatalf("expected BlockReason to mention Windows 11, got %q", status.BlockReason)
	}
}

func TestEvaluateHost_NonAMD64ArchBlocked(t *testing.T) {
	status := EvaluateHost(26100, "arm64", "AuthenticAMD")

	if status.SupportedOS {
		t.Fatalf("expected SupportedOS=false for arm64 architecture")
	}
	if status.BlockReason == "" {
		t.Fatalf("expected non-empty BlockReason for non-amd64 architecture")
	}
	if !strings.Contains(status.BlockReason, "x64") {
		t.Fatalf("expected BlockReason to mention x64, got %q", status.BlockReason)
	}
}

func TestEvaluateHost_BoundariesAndCombinedBlock(t *testing.T) {
	win11Min := EvaluateHost(22000, "amd64", "AuthenticAMD")
	if !win11Min.SupportedOS || win11Min.BlockReason != "" {
		t.Fatalf("expected build 22000 to be supported, got %+v", win11Min)
	}

	preWin11 := EvaluateHost(21999, "amd64", "AuthenticAMD")
	if preWin11.SupportedOS || !strings.Contains(preWin11.BlockReason, "Windows 11") {
		t.Fatalf("expected build 21999 to be blocked mentioning Windows 11, got %+v", preWin11)
	}

	bothBad := EvaluateHost(19045, "386", "GenuineIntel")
	if bothBad.SupportedOS {
		t.Fatalf("expected SupportedOS=false when both OS and arch are unsupported")
	}
	if !strings.Contains(bothBad.BlockReason, "Windows 11") || !strings.Contains(bothBad.BlockReason, "x64") {
		t.Fatalf("expected combined BlockReason to mention both Windows 11 and x64, got %q", bothBad.BlockReason)
	}
}

func TestNewWindowsService_HostInfoAndIsElevated(t *testing.T) {
	svc := NewWindowsService()
	if svc == nil {
		t.Fatal("expected NewWindowsService() to return non-nil Service")
	}

	info := svc.HostInfo()
	if info.Build == 0 {
		t.Fatalf("expected non-zero Windows build number, got %+v", info)
	}
	if info.Arch == "" {
		t.Fatalf("expected non-empty Arch, got %+v", info)
	}

	if _, err := svc.IsElevated(); err != nil {
		t.Fatalf("IsElevated() returned unexpected error: %v", err)
	}
}

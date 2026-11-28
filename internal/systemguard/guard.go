// Package systemguard implements fail-closed topology validation and active
// Windows system drive protection while permitting retired foreign OS drives
// with explicit warning metadata.
package systemguard

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"cleanslate/internal/discovery"
)

// VolumeExtent describes the physical disk numbers backing a single Windows volume.
type VolumeExtent struct {
	VolumeGUID    string
	MountPoint    string
	DiskNumbers   []uint32
	BenignNonDisk bool
	Err           error
}

// TopologySnapshot captures the active host storage topology and system roles
// used by Evaluate to classify drive protection fail-closed.
type TopologySnapshot struct {
	VolumeExtents      []VolumeExtent
	TotalMappedVolumes int
	EnumerationErr     error
	ActiveOSDisks      map[uint32]string
	ActiveBootDisks    map[uint32]string
	ActiveWinREDisks   map[uint32]string
	PagefileDisks      map[uint32]string
	HiberOrDumpDisks   map[uint32]string
	DynamicOrPoolDisks map[uint32]string
	ForeignOSDisks     map[uint32][]string
}

// GuardResult holds the evaluated drives along with any global fail-closed block
// reason and the count of successfully mapped volumes.
type GuardResult struct {
	Drives            []discovery.DriveInfo
	GlobalBlockReason string
	MappedVolumeCount int
}

// TopologySource queries the live host for a TopologySnapshot.
type TopologySource interface {
	Snapshot(ctx context.Context) (TopologySnapshot, error)
}

// Evaluate applies fail-closed system protection and topology rules to drives
// without mutating the caller's slice.
func Evaluate(drives []discovery.DriveInfo, topo TopologySnapshot) GuardResult {
	outDrives := make([]discovery.DriveInfo, len(drives))
	for i, d := range drives {
		outDrives[i] = cloneDriveInfo(d)
	}

	mappedCount := topo.TotalMappedVolumes
	if mappedCount == 0 {
		for _, ext := range topo.VolumeExtents {
			if ext.Err == nil && !ext.BenignNonDisk && len(ext.DiskNumbers) > 0 {
				mappedCount++
			}
		}
	}

	var globalIssues []string
	if topo.EnumerationErr != nil {
		globalIssues = append(globalIssues, "volume enumeration failed: "+topo.EnumerationErr.Error())
	}
	for _, ext := range topo.VolumeExtents {
		if ext.Err != nil && !ext.BenignNonDisk {
			globalIssues = append(globalIssues, fmt.Sprintf("unresolved volume %s: %v", volumeDisplayName(ext), ext.Err))
		} else if ext.Err == nil && !ext.BenignNonDisk && len(ext.DiskNumbers) == 0 {
			globalIssues = append(globalIssues, fmt.Sprintf("unresolved volume %s: 0 physical disk extents", volumeDisplayName(ext)))
		}
	}

	if len(globalIssues) > 0 {
		globalReason := "Volume topology could not be resolved (fail-closed): " + strings.Join(globalIssues, "; ")
		for i := range outDrives {
			outDrives[i].Eligibility = discovery.Blocked
			outDrives[i].StatusLabel = "Blocked · unresolved topology"
			outDrives[i].BlockReasons = appendUniqueStrings(outDrives[i].BlockReasons, globalReason)
		}
		return GuardResult{
			Drives:            outDrives,
			GlobalBlockReason: globalReason,
			MappedVolumeCount: mappedCount,
		}
	}

	spannedReasons := make(map[uint32][]string)
	for _, ext := range topo.VolumeExtents {
		if ext.Err != nil || ext.BenignNonDisk {
			continue
		}
		uniqueDisks := uniqueSortedUint32s(ext.DiskNumbers)
		if len(uniqueDisks) > 1 {
			reason := fmt.Sprintf("Spanned / multi-disk volume %s across disks %s", volumeDisplayName(ext), joinUint32s(uniqueDisks))
			for _, dn := range uniqueDisks {
				spannedReasons[dn] = appendUniqueStrings(spannedReasons[dn], reason)
			}
		}
	}

	for i := range outDrives {
		d := &outDrives[i]
		dn := d.DiskNumber

		var protectReasons []string
		var shortLabels []string
		addProtect := func(short string, detail string) {
			shortLabels = appendUniqueStrings(shortLabels, short)
			protectReasons = appendUniqueStrings(protectReasons, detail)
		}

		hasOS := false
		hasBoot := false
		if detail, ok := topo.ActiveOSDisks[dn]; ok {
			hasOS = true
			addProtect("active OS", formatProtectReason("Active Windows OS disk", detail))
		}
		if detail, ok := topo.ActiveBootDisks[dn]; ok {
			hasBoot = true
			addProtect("active boot / EFI", formatProtectReason("Active boot / EFI system disk", detail))
		}
		if detail, ok := topo.ActiveWinREDisks[dn]; ok {
			addProtect("active WinRE", formatProtectReason("Active Windows Recovery (WinRE) disk", detail))
		}
		if detail, ok := topo.PagefileDisks[dn]; ok {
			addProtect("active pagefile", formatProtectReason("Active Windows pagefile disk", detail))
		}
		if detail, ok := topo.HiberOrDumpDisks[dn]; ok {
			addProtect("hibernation / crash dump", formatProtectReason("Active hibernation / crash dump disk", detail))
		}
		for _, reason := range spannedReasons[dn] {
			addProtect("spanned volume", reason)
		}
		if detail, ok := topo.DynamicOrPoolDisks[dn]; ok {
			addProtect("Storage Spaces / dynamic", formatProtectReason("Storage Spaces pool or dynamic/clustered disk", detail))
		}

		if len(protectReasons) > 0 {
			short := shortLabels[0]
			if hasOS && hasBoot {
				short = "system & boot"
			}
			d.Eligibility = discovery.Protected
			d.StatusLabel = "Protected · " + short
			d.BlockReasons = appendUniqueStrings(protectReasons, d.BlockReasons...)
			continue
		}

		if foreign := topo.ForeignOSDisks[dn]; len(foreign) > 0 {
			d.ForeignOSPartitions = appendUniqueStrings(d.ForeignOSPartitions, foreign...)
			markForeignVolumes(d.Volumes, d.ForeignOSPartitions)
		}
	}

	return GuardResult{
		Drives:            outDrives,
		MappedVolumeCount: mappedCount,
	}
}

func cloneDriveInfo(d discovery.DriveInfo) discovery.DriveInfo {
	out := d
	if len(d.Volumes) > 0 {
		out.Volumes = append([]discovery.VolumeSummary(nil), d.Volumes...)
	}
	if len(d.BlockReasons) > 0 {
		out.BlockReasons = append([]string(nil), d.BlockReasons...)
	}
	if len(d.ForeignOSPartitions) > 0 {
		out.ForeignOSPartitions = append([]string(nil), d.ForeignOSPartitions...)
	}
	return out
}

func markForeignVolumes(volumes []discovery.VolumeSummary, foreignRoles []string) {
	for i := range volumes {
		role := strings.TrimSpace(volumes[i].Role)
		if role == "" {
			continue
		}
		for _, f := range foreignRoles {
			if strings.EqualFold(role, strings.TrimSpace(f)) {
				volumes[i].IsForeignOS = true
				break
			}
		}
	}
}

func volumeDisplayName(ext VolumeExtent) string {
	if mp := strings.TrimSpace(ext.MountPoint); mp != "" {
		return mp
	}
	if guid := strings.TrimSpace(ext.VolumeGUID); guid != "" {
		return guid
	}
	return "unknown volume"
}

func formatProtectReason(prefix string, detail string) string {
	trimmed := strings.TrimSpace(detail)
	if trimmed == "" {
		return prefix
	}
	return prefix + ": " + trimmed
}

func appendUniqueStrings(dst []string, items ...string) []string {
	seen := make(map[string]struct{}, len(dst)+len(items))
	out := make([]string, 0, len(dst)+len(items))
	for _, s := range dst {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	for _, s := range items {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

func uniqueSortedUint32s(nums []uint32) []uint32 {
	if len(nums) == 0 {
		return nil
	}
	seen := make(map[uint32]struct{}, len(nums))
	out := make([]uint32, 0, len(nums))
	for _, n := range nums {
		if _, ok := seen[n]; !ok {
			seen[n] = struct{}{}
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func joinUint32s(nums []uint32) string {
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = fmt.Sprintf("%d", n)
	}
	return strings.Join(parts, ", ")
}

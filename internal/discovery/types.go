// Package discovery defines physical drive domain models, fail-closed
// media/identity classification, and read-only Windows physical drive probing.
package discovery

import (
	"context"
	"strings"
)

// MediaType represents the positively determined storage media category.
type MediaType string

const (
	MediaHDD            MediaType = "HDD"
	MediaSSD            MediaType = "SSD"
	MediaNVMe           MediaType = "NVMe"
	MediaSCM            MediaType = "SCM"
	MediaRemovableFlash MediaType = "Removable Flash"
	MediaUnknown        MediaType = "Unknown"
)

// BusType represents the storage transport bus reported by Windows.
type BusType string

const (
	BusSATA    BusType = "SATA"
	BusNVMe    BusType = "NVMe"
	BusUSB     BusType = "USB"
	BusSAS     BusType = "SAS"
	BusRAID    BusType = "RAID"
	BusSpaces  BusType = "Storage Spaces"
	BusUnknown BusType = "Unknown"
)

// Eligibility describes whether a physical drive may be wiped and by what path.
type Eligibility string

const (
	EligibleOverwrite      Eligibility = "eligible_overwrite"
	EligibleNativeSanitize Eligibility = "eligible_native_sanitize"
	Protected              Eligibility = "protected"
	Blocked                Eligibility = "blocked"
)

// SanitizeMethod identifies the hardware sanitize method for SSD/NVMe drives.
type SanitizeMethod string

const (
	SanitizeNone        SanitizeMethod = ""
	SanitizeBlockErase  SanitizeMethod = "block_erase"
	SanitizeCryptoErase SanitizeMethod = "crypto_erase"
	SanitizeDefault     SanitizeMethod = "default"
	SanitizeSATADefault SanitizeMethod = "sata_default"
)

// StableIdentity captures the immutable hardware attributes used to re-identify
// a physical drive across re-enumerations and before destructive writes.
type StableIdentity struct {
	Serial        string
	UniqueID      string
	Model         string
	CapacityBytes uint64
	Bus           BusType
	Media         MediaType
}

// DisplaySerial returns the trimmed serial number if present, otherwise the
// trimmed UniqueID, or an empty string when neither identifier is available.
func (s StableIdentity) DisplaySerial() string {
	if serial := strings.TrimSpace(s.Serial); serial != "" {
		return serial
	}
	return strings.TrimSpace(s.UniqueID)
}

// Matches reports whether s and other refer to the same physical storage device
// using normalized serial/UniqueID, trimmed model, exact capacity, bus, and media.
// An identity lacking both serial and UniqueID never matches.
func (s StableIdentity) Matches(other StableIdentity) bool {
	sSerial := strings.TrimSpace(s.Serial)
	oSerial := strings.TrimSpace(other.Serial)
	sUID := strings.TrimSpace(s.UniqueID)
	oUID := strings.TrimSpace(other.UniqueID)

	if (sSerial == "" && sUID == "") || (oSerial == "" && oUID == "") {
		return false
	}
	if !strings.EqualFold(sSerial, oSerial) || !strings.EqualFold(sUID, oUID) {
		return false
	}
	if strings.TrimSpace(s.Model) != strings.TrimSpace(other.Model) {
		return false
	}
	if s.CapacityBytes == 0 || s.CapacityBytes != other.CapacityBytes {
		return false
	}
	if s.Bus != other.Bus || s.Media != other.Media {
		return false
	}
	return true
}

// NormalizeUniqueIDToken normalizes hardware unique identifiers (NAA, EUI-64, NGUID)
// by trimming prefixes/separators and lowercasing for cross-source comparison.
func NormalizeUniqueIDToken(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "naa.")
	s = strings.TrimPrefix(s, "eui.")
	replacer := strings.NewReplacer("-", "", ":", "", " ", "")
	return replacer.Replace(s)
}

// MatchesAnyUniqueID reports whether expectedUID matches any candidate identifier
// after token normalization (or via 64-bit+ substring containment for compound IDs).
func MatchesAnyUniqueID(expectedUID string, candidateIDs []string) bool {
	normExp := NormalizeUniqueIDToken(expectedUID)
	if normExp == "" {
		return false
	}
	for _, id := range candidateIDs {
		normCand := NormalizeUniqueIDToken(id)
		if normCand == "" {
			continue
		}
		if normCand == normExp || (len(normCand) >= 16 && strings.Contains(normExp, normCand)) || (len(normExp) >= 16 && strings.Contains(normCand, normExp)) {
			return true
		}
	}
	return false
}

// VolumeSummary describes a partition or volume residing on a physical disk.
type VolumeSummary struct {
	GUID        string
	MountPoint  string
	Label       string
	FileSystem  string
	SizeBytes   uint64
	Role        string
	IsForeignOS bool
}

// DriveInfo is the classified, operator-facing representation of a physical drive.
type DriveInfo struct {
	DiskNumber              uint32
	DevicePath              string
	Identity                StableIdentity
	LogicalSectorBytes      uint32
	PhysicalSectorBytes     uint32
	SpindleRPM              uint32
	IsUSB                   bool
	IsRemovable             bool
	USBBridge               string
	Volumes                 []VolumeSummary
	NativeSanitizeSupported bool
	NativeSanitizeMethod    SanitizeMethod
	NativeSanitizeNote      string
	Eligibility             Eligibility
	StatusLabel             string
	BlockReasons            []string
	ForeignOSPartitions     []string
}

// RawDiskProbe holds raw WMI and Win32 IOCTL telemetry collected for one drive.
type RawDiskProbe struct {
	DiskNumber          uint32
	DevicePath          string
	Model               string
	WMISerial           string
	IOCTLSerial         string
	UniqueID            string
	UniqueIDs           []string
	WMICapacityBytes    uint64
	IOCTLCapacityBytes  uint64
	LogicalSectorBytes  uint32
	PhysicalSectorBytes uint32
	Bus                 BusType
	WMIMediaType        uint16
	RemovableMedia      bool
	SpindleSpeed        uint32
	IncursSeekPenalty   *bool
	PnPDeviceID         string
	NVMeSanicap         *uint32
	ATAWord217          *uint16
	ATAWord59           *uint16
	IsReadOnly          bool
	IsOffline           bool
	Volumes             []VolumeSummary
}

// DiskProber enumerates physical drives and performs direct read-only device probes.
type DiskProber interface {
	Enumerate(ctx context.Context) ([]DriveInfo, error)
	ProbeDevicePath(ctx context.Context, devicePath string) (RawDiskProbe, error)
}

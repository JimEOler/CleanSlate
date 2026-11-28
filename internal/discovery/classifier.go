package discovery

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

const (
	wmiMediaUnspecified uint16 = 0
	wmiMediaHDD         uint16 = 3
	wmiMediaSSD         uint16 = 4
	wmiMediaSCM         uint16 = 5

	ataWord217NonRotating uint16 = 0x0001
	ataWord217MinRPM      uint16 = 0x0401
	ataWord217MaxRPM      uint16 = 0xFFFE
	ataWord59SanitizeBit  uint16 = 1 << 12

	nvmeSanicapCryptoBit    uint32 = 1 << 0
	nvmeSanicapBlockBit     uint32 = 1 << 1
	nvmeSanicapOverwriteBit uint32 = 1 << 2
)

var (
	vidRegex = regexp.MustCompile(`(?i)VID_([0-9A-F]{4})`)
	pidRegex = regexp.MustCompile(`(?i)PID_([0-9A-F]{4})`)
)

// ParseUSBVidPid extracts an uppercase "VID:PID" string (for example "152D:0583")
// from a Windows PnP device instance ID, or "" if either identifier is missing.
func ParseUSBVidPid(pnpID string) string {
	vidMatch := vidRegex.FindStringSubmatch(pnpID)
	pidMatch := pidRegex.FindStringSubmatch(pnpID)
	if len(vidMatch) < 2 || len(pidMatch) < 2 {
		return ""
	}
	return strings.ToUpper(vidMatch[1] + ":" + pidMatch[1])
}

// ResolveMediaType determines the drive's MediaType and spindle RPM without ever
// inferring HDD from IncursSeekPenalty (which Windows defaults to true on USB).
func ResolveMediaType(p RawDiskProbe) (MediaType, uint32) {
	if p.WMIMediaType == wmiMediaSCM {
		return MediaSCM, 0
	}
	if p.Bus == BusNVMe {
		return MediaNVMe, 0
	}

	switch p.WMIMediaType {
	case wmiMediaHDD:
		rpm := p.SpindleSpeed
		if rpm == 0 && p.ATAWord217 != nil && isValidATARPM(*p.ATAWord217) {
			rpm = uint32(*p.ATAWord217)
		}
		return MediaHDD, rpm
	case wmiMediaSSD:
		return MediaSSD, 0
	case wmiMediaUnspecified:
		if p.ATAWord217 != nil {
			word217 := *p.ATAWord217
			if isValidATARPM(word217) {
				return MediaHDD, uint32(word217)
			}
			if word217 == ataWord217NonRotating {
				return MediaSSD, 0
			}
		}
		if p.Bus == BusUSB && p.RemovableMedia {
			return MediaRemovableFlash, 0
		}
		return MediaUnknown, 0
	default:
		return MediaUnknown, 0
	}
}

func isValidATARPM(word217 uint16) bool {
	return word217 >= ataWord217MinRPM && word217 <= ataWord217MaxRPM
}

// ResolveNativeSanitize evaluates hardware sanitize capability and selects the
// method precedence for NVMe (Block Erase -> Crypto Erase -> Default) and SATA SSD.
func ResolveNativeSanitize(media MediaType, p RawDiskProbe) (bool, SanitizeMethod, string) {
	switch media {
	case MediaNVMe:
		if p.NVMeSanicap == nil {
			return false, SanitizeNone, "NVMe sanitize capability (SANICAP) could not be read from controller."
		}
		sanicap := *p.NVMeSanicap
		switch {
		case sanicap&nvmeSanicapBlockBit != 0:
			return true, SanitizeBlockErase, "NVMe Block Erase supported (SANICAP bit 1); executed via Windows IOCTL_STORAGE_REINITIALIZE_MEDIA."
		case sanicap&nvmeSanicapCryptoBit != 0:
			return true, SanitizeCryptoErase, "NVMe Crypto Erase supported (SANICAP bit 0); executed via Windows IOCTL_STORAGE_REINITIALIZE_MEDIA."
		case sanicap&nvmeSanicapOverwriteBit != 0:
			return true, SanitizeDefault, "NVMe Overwrite sanitize supported (SANICAP bit 2); executed via Windows IOCTL_STORAGE_REINITIALIZE_MEDIA (default method)."
		default:
			return false, SanitizeNone, "NVMe controller reports no SANICAP sanitize methods (Crypto/Block/Overwrite bits are all 0)."
		}

	case MediaSSD:
		if p.ATAWord59 != nil {
			if (*p.ATAWord59 & ataWord59SanitizeBit) != 0 {
				return true, SanitizeSATADefault, "ATA Sanitize Feature Set supported (Identify Word 59 bit 12). Note: the Windows storage driver may still reject IOCTL_STORAGE_REINITIALIZE_MEDIA at runtime."
			}
			return false, SanitizeNone, "SATA SSD does not report ATA Sanitize Feature Set support (Identify Word 59 bit 12 is 0)."
		}
		if p.Bus == BusUSB {
			return false, SanitizeNone, "USB bridge did not expose ATA Sanitize capability (Identify Word 59 unavailable)."
		}
		return false, SanitizeNone, "ATA Identify Device Word 59 could not be read to verify sanitize support."

	case MediaRemovableFlash:
		return false, SanitizeNone, "Removable USB flash drives do not expose ATA/NVMe firmware sanitize. Host overwrite is available, though wear-leveled/spare flash blocks outside host-visible LBAs cannot be independently verified."

	default:
		return false, SanitizeNone, "Device-native sanitize is only supported on positively identified SSD or NVMe drives."
	}
}

// BuildDriveInfo classifies a RawDiskProbe into a fail-closed DriveInfo.
func BuildDriveInfo(p RawDiskProbe) DriveInfo {
	model := strings.TrimSpace(p.Model)
	wmiSerial := strings.TrimSpace(p.WMISerial)
	ioctlSerial := strings.TrimSpace(p.IOCTLSerial)
	uniqueID := strings.TrimSpace(p.UniqueID)

	devicePath := strings.TrimSpace(p.DevicePath)
	if devicePath == "" {
		devicePath = fmt.Sprintf(`\\.\PHYSICALDRIVE%d`, p.DiskNumber)
	}

	bus := p.Bus
	if bus == "" {
		bus = BusUnknown
	}
	isUSB := bus == BusUSB
	var usbBridge string
	if isUSB {
		usbBridge = ParseUSBVidPid(p.PnPDeviceID)
	}

	var reasons []string
	var shortBlock string
	addBlock := func(short string, detail string) {
		if shortBlock == "" {
			shortBlock = short
		}
		reasons = append(reasons, detail)
	}

	if wmiSerial != "" && ioctlSerial != "" && !strings.EqualFold(wmiSerial, ioctlSerial) {
		addBlock("serial conflict", fmt.Sprintf("Serial conflict between WMI (%q) and device IOCTL (%q)", wmiSerial, ioctlSerial))
	}
	serial := ioctlSerial
	if serial == "" {
		serial = wmiSerial
	}
	if serial == "" && uniqueID == "" {
		addBlock("missing identity", "Missing serial number and unique ID (cannot safely verify target identity)")
	}

	switch {
	case p.WMICapacityBytes == 0 && p.IOCTLCapacityBytes == 0:
		addBlock("zero capacity", "Drive capacity is unavailable (0 bytes)")
	case p.IOCTLCapacityBytes == 0:
		addBlock("missing capacity", "Authoritative IOCTL drive capacity is unavailable (0 bytes)")
	case p.WMICapacityBytes == 0:
		addBlock("missing capacity", "WMI drive capacity is unavailable (0 bytes)")
	case p.WMICapacityBytes != p.IOCTLCapacityBytes:
		addBlock("capacity conflict", fmt.Sprintf("Capacity conflict between WMI (%d bytes) and device IOCTL (%d bytes)", p.WMICapacityBytes, p.IOCTLCapacityBytes))
	}

	capacityBytes := p.IOCTLCapacityBytes
	if capacityBytes == 0 {
		capacityBytes = p.WMICapacityBytes
	}

	if bus == BusSpaces {
		addBlock("storage spaces", "Storage Spaces virtual/pool disk cannot be directly wiped")
	}
	if bus == BusRAID {
		addBlock("raid array", "RAID array whose underlying physical members cannot be safely resolved")
	}
	if p.IsReadOnly {
		addBlock("read-only", "Drive is marked read-only")
	}
	if p.IsOffline {
		addBlock("offline", "Drive is offline")
	}

	media, rpm := ResolveMediaType(p)
	sanitizeSupported, sanitizeMethod, sanitizeNote := ResolveNativeSanitize(media, p)

	switch media {
	case MediaUnknown:
		addBlock("unknown media", "Media type is unknown (cannot safely select overwrite or native sanitize)")
	case MediaSCM:
		addBlock("unsupported SCM", "Storage Class Memory (SCM) media is not supported")
	case MediaSSD, MediaNVMe:
		if !sanitizeSupported {
			addBlock("no native sanitize", sanitizeNote)
		}
	}

	logicalSector := p.LogicalSectorBytes
	physicalSector := p.PhysicalSectorBytes
	if physicalSector == 0 {
		physicalSector = logicalSector
	}

	var eligibility Eligibility
	var statusLabel string
	switch {
	case len(reasons) > 0:
		eligibility = Blocked
		statusLabel = "Blocked · " + shortBlock
	case media == MediaHDD:
		eligibility = EligibleOverwrite
		statusLabel = "Eligible · overwrite"
	case media == MediaRemovableFlash:
		eligibility = EligibleOverwrite
		statusLabel = "Eligible · overwrite (USB flash)"
	case (media == MediaSSD || media == MediaNVMe) && sanitizeSupported:
		eligibility = EligibleNativeSanitize
		statusLabel = "Eligible · native sanitize"
	default:
		eligibility = Blocked
		reasons = append(reasons, "Drive did not qualify for overwrite or native sanitize")
		statusLabel = "Blocked · ineligible"
	}

	var volumes []VolumeSummary
	if len(p.Volumes) > 0 {
		volumes = append([]VolumeSummary(nil), p.Volumes...)
	}

	return DriveInfo{
		DiskNumber: p.DiskNumber,
		DevicePath: devicePath,
		Identity: StableIdentity{
			Serial:        serial,
			UniqueID:      uniqueID,
			Model:         model,
			CapacityBytes: capacityBytes,
			Bus:           bus,
			Media:         media,
		},
		LogicalSectorBytes:      logicalSector,
		PhysicalSectorBytes:     physicalSector,
		SpindleRPM:              rpm,
		IsUSB:                   isUSB,
		IsRemovable:             p.RemovableMedia,
		USBBridge:               usbBridge,
		Volumes:                 volumes,
		NativeSanitizeSupported: sanitizeSupported,
		NativeSanitizeMethod:    sanitizeMethod,
		NativeSanitizeNote:      sanitizeNote,
		Eligibility:             eligibility,
		StatusLabel:             statusLabel,
		BlockReasons:            reasons,
	}
}

const storageIDAssocDevice uint32 = 0

// ParseStorageDeviceIDDescriptor parses a Windows STORAGE_DEVICE_ID_DESCRIPTOR
// (VPD Page 0x83) buffer, keeping only device-associated identifiers (Association == 0).
func ParseStorageDeviceIDDescriptor(buf []byte) []string {
	if len(buf) < 12 {
		return nil
	}
	descSize := binary.LittleEndian.Uint32(buf[4:8])
	numIDs := binary.LittleEndian.Uint32(buf[8:12])
	limit := len(buf)
	if descSize > 0 && int(descSize) < limit {
		limit = int(descSize)
	}
	if limit < 12 || numIDs == 0 {
		return nil
	}

	var ids []string
	seen := make(map[string]struct{})
	addID := func(id string) {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			return
		}
		if _, exists := seen[trimmed]; exists {
			return
		}
		seen[trimmed] = struct{}{}
		ids = append(ids, trimmed)
	}

	off := 12
	for i := uint32(0); i < numIDs && off+16 <= limit; i++ {
		codeSet := binary.LittleEndian.Uint32(buf[off : off+4])
		idSize := int(binary.LittleEndian.Uint16(buf[off+8 : off+10]))
		nextOff := int(binary.LittleEndian.Uint16(buf[off+10 : off+12]))
		assoc := binary.LittleEndian.Uint32(buf[off+12 : off+16])
		payloadStart := off + 16
		payloadEnd := payloadStart + idSize
		if assoc == storageIDAssocDevice && idSize > 0 && payloadEnd <= limit {
			raw := buf[payloadStart:payloadEnd]
			if !allZeroBytes(raw) {
				if codeSet == 2 || codeSet == 3 {
					if s := strings.TrimSpace(strings.TrimRight(string(raw), "\x00")); s != "" {
						addID(s)
					}
				}
				addID(strings.ToUpper(hex.EncodeToString(raw)))
			}
		}
		if nextOff < 16 {
			break
		}
		off += nextOff
	}
	return ids
}

func allZeroBytes(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

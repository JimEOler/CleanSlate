//go:build windows

package discovery

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
)

const (
	ioctlDiskGetLengthInfo      uint32 = 0x0007405C
	ioctlDiskGetDriveGeometryEx uint32 = 0x000700A0
	ioctlStorageQueryProperty   uint32 = 0x002D1400

	storagePropertyStandardQuery          uint32 = 0
	storageDeviceProperty                 uint32 = 0
	storageDeviceIDProperty               uint32 = 2
	storageAccessAlignmentProperty        uint32 = 6
	storageDeviceSeekPenaltyProperty      uint32 = 7
	storageAdapterProtocolSpecificProp    uint32 = 49
	storageDeviceProtocolSpecificProperty uint32 = 50

	protocolTypeAta  uint32 = 2
	protocolTypeNvme uint32 = 3

	ataDataTypeIdentify       uint32 = 1
	nvmeDataTypeIdentify      uint32 = 1
	nvmeIdentifyCNSController uint32 = 0x01

	nvmeIdentifySize = 4096
	ataIdentifySize  = 512

	hrSFalse         uintptr = 0x00000001
	hrRPCChangedMode uintptr = 0x80010106

	gptTypeEFI      = "{C12A7328-F81F-11D2-BA4B-00A0C93EC93B}"
	gptTypeRecovery = "{DE94BBA4-06D1-4D40-A16A-BFD50179D6AC}"
	gptTypeMSR      = "{E3C9E316-0B5C-4DB8-817D-F92DF00215AE}"
)

var (
	modCfgMgr32          = windows.NewLazySystemDLL("cfgmgr32.dll")
	procCMLocateDevNodeW = modCfgMgr32.NewProc("CM_Locate_DevNodeW")
	procCMGetParent      = modCfgMgr32.NewProc("CM_Get_Parent")
	procCMGetDeviceIDW   = modCfgMgr32.NewProc("CM_Get_Device_IDW")
)

type getLengthInformation struct {
	Length int64
}

type diskGeometry struct {
	Cylinders         int64
	MediaType         uint32
	TracksPerCylinder uint32
	SectorsPerTrack   uint32
	BytesPerSector    uint32
}

type diskGeometryEx struct {
	Geometry diskGeometry
	DiskSize int64
	Data     [224]byte
}

type storagePropertyQuery struct {
	PropertyID uint32
	QueryType  uint32
	Additional [4]byte
}

type storageDeviceDescriptorHeader struct {
	Version               uint32
	Size                  uint32
	DeviceType            byte
	DeviceTypeModifier    byte
	RemovableMedia        byte
	CommandQueueing       byte
	VendorIDOffset        uint32
	ProductIDOffset       uint32
	ProductRevisionOffset uint32
	SerialNumberOffset    uint32
	BusType               uint32
	RawPropertiesLength   uint32
}

type storageAccessAlignmentDescriptor struct {
	Version                       uint32
	Size                          uint32
	BytesPerCacheLine             uint32
	BytesOffsetForCacheAlignment  uint32
	BytesPerLogicalSector         uint32
	BytesPerPhysicalSector        uint32
	BytesOffsetForSectorAlignment uint32
}

type deviceSeekPenaltyDescriptor struct {
	Version           uint32
	Size              uint32
	IncursSeekPenalty byte
	_                 [3]byte
}

type storageProtocolQueryHeader struct {
	PropertyID uint32
	QueryType  uint32
}

type storageProtocolSpecificData struct {
	ProtocolType                 uint32
	DataType                     uint32
	ProtocolDataRequestValue     uint32
	ProtocolDataRequestSubValue  uint32
	ProtocolDataOffset           uint32
	ProtocolDataLength           uint32
	FixedProtocolReturnData      uint32
	ProtocolDataRequestSubValue2 uint32
	ProtocolDataRequestSubValue3 uint32
	ProtocolDataRequestSubValue4 uint32
}

type windowsProber struct{}

// NewWindowsProber returns a pure-Go DiskProber backed by WMI and Win32 IOCTLs.
func NewWindowsProber() DiskProber {
	return &windowsProber{}
}

type wmiDiskRecord struct {
	DiskNumber          uint32
	Model               string
	WMISerial           string
	UniqueID            string
	WMICapacityBytes    uint64
	LogicalSectorBytes  uint32
	PhysicalSectorBytes uint32
	Bus                 BusType
	WMIMediaType        uint16
	RemovableMedia      bool
	SpindleSpeed        uint32
	PnPDeviceID         string
	IsReadOnly          bool
	IsOffline           bool
	Volumes             []VolumeSummary
}

type wmiVolumeRecord struct {
	GUID       string
	MountPoint string
	Label      string
	FileSystem string
	SizeBytes  uint64
}

func (p *windowsProber) Enumerate(ctx context.Context) ([]DriveInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	records, err := collectWMIDisks(ctx)
	if err != nil {
		return nil, err
	}

	diskNums := make([]uint32, 0, len(records))
	for num := range records {
		diskNums = append(diskNums, num)
	}
	sort.Slice(diskNums, func(i, j int) bool { return diskNums[i] < diskNums[j] })

	drives := make([]DriveInfo, 0, len(diskNums))
	for _, num := range diskNums {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rec := records[num]
		devicePath := fmt.Sprintf(`\\.\PHYSICALDRIVE%d`, num)

		probe, probeErr := p.ProbeDevicePath(ctx, devicePath)
		if probeErr != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		merged := mergeWMIAndIOCTL(rec, devicePath, probe, probeErr == nil)
		drives = append(drives, BuildDriveInfo(merged))
	}
	return drives, nil
}

func mergeWMIAndIOCTL(wmiRec *wmiDiskRecord, devicePath string, ioctlProbe RawDiskProbe, ioctlOK bool) RawDiskProbe {
	out := RawDiskProbe{
		DiskNumber:          wmiRec.DiskNumber,
		DevicePath:          devicePath,
		Model:               wmiRec.Model,
		WMISerial:           wmiRec.WMISerial,
		UniqueID:            wmiRec.UniqueID,
		WMICapacityBytes:    wmiRec.WMICapacityBytes,
		LogicalSectorBytes:  wmiRec.LogicalSectorBytes,
		PhysicalSectorBytes: wmiRec.PhysicalSectorBytes,
		Bus:                 wmiRec.Bus,
		WMIMediaType:        wmiRec.WMIMediaType,
		RemovableMedia:      wmiRec.RemovableMedia,
		SpindleSpeed:        wmiRec.SpindleSpeed,
		PnPDeviceID:         wmiRec.PnPDeviceID,
		IsReadOnly:          wmiRec.IsReadOnly,
		IsOffline:           wmiRec.IsOffline,
		Volumes:             wmiRec.Volumes,
	}
	if !ioctlOK {
		return out
	}

	out.IOCTLSerial = ioctlProbe.IOCTLSerial
	out.UniqueIDs = append([]string(nil), ioctlProbe.UniqueIDs...)
	if out.UniqueID == "" && ioctlProbe.UniqueID != "" {
		out.UniqueID = ioctlProbe.UniqueID
	}
	out.IOCTLCapacityBytes = ioctlProbe.IOCTLCapacityBytes
	out.IncursSeekPenalty = ioctlProbe.IncursSeekPenalty
	if ioctlProbe.RemovableMedia {
		out.RemovableMedia = true
	}
	out.NVMeSanicap = ioctlProbe.NVMeSanicap
	out.ATAWord217 = ioctlProbe.ATAWord217
	out.ATAWord59 = ioctlProbe.ATAWord59

	if out.Model == "" {
		out.Model = ioctlProbe.Model
	}
	if out.Bus == "" || out.Bus == BusUnknown {
		out.Bus = ioctlProbe.Bus
	}
	if ioctlProbe.LogicalSectorBytes > 0 {
		out.LogicalSectorBytes = ioctlProbe.LogicalSectorBytes
	}
	if ioctlProbe.PhysicalSectorBytes > 0 {
		out.PhysicalSectorBytes = ioctlProbe.PhysicalSectorBytes
	}
	return out
}

func (p *windowsProber) ProbeDevicePath(ctx context.Context, devicePath string) (RawDiskProbe, error) {
	if err := ctx.Err(); err != nil {
		return RawDiskProbe{}, err
	}
	trimmedPath := strings.TrimSpace(devicePath)
	if trimmedPath == "" {
		return RawDiskProbe{}, errors.New("device path must not be empty")
	}

	pathPtr, err := windows.UTF16PtrFromString(trimmedPath)
	if err != nil {
		return RawDiskProbe{}, fmt.Errorf("encode device path %q: %w", trimmedPath, err)
	}

	handle, err := windows.CreateFile(
		pathPtr,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		return RawDiskProbe{}, fmt.Errorf("open %s: %w", trimmedPath, err)
	}
	defer windows.CloseHandle(handle)

	return probeDeviceHandle(handle, trimmedPath)
}

func probeDeviceHandle(handle windows.Handle, trimmedPath string) (RawDiskProbe, error) {
	capacityBytes, err := queryLengthInfo(handle)
	if err != nil {
		return RawDiskProbe{}, fmt.Errorf("IOCTL_DISK_GET_LENGTH_INFO on %s: %w", trimmedPath, err)
	}

	var geomSectorBytes uint32
	if geom, geomErr := queryDriveGeometryEx(handle); geomErr == nil {
		geomSectorBytes = geom.Geometry.BytesPerSector
	}

	devDesc, _ := queryStorageDeviceDescriptor(handle)
	uniqueIDs := QueryStorageDeviceIDs(handle)
	var uniqueID string
	if len(uniqueIDs) > 0 {
		uniqueID = uniqueIDs[0]
	}

	logicalSector, physicalSector, _ := queryAccessAlignment(handle)
	if logicalSector == 0 {
		logicalSector = geomSectorBytes
	}
	if physicalSector == 0 {
		physicalSector = logicalSector
	}

	seekPenalty := querySeekPenalty(handle)

	var nvmeSanicap *uint32
	var ataWord59 *uint16
	var ataWord217 *uint16

	switch devDesc.Bus {
	case BusNVMe:
		if v, ok := queryNVMeSanicap(handle); ok {
			nvmeSanicap = &v
		}
	case BusSATA, BusUSB:
		if w59, w217, ok := queryATAIdentifyWords(handle); ok {
			ataWord59 = &w59
			ataWord217 = &w217
		}
	}

	probe := RawDiskProbe{
		DiskNumber:          parseDiskNumber(trimmedPath),
		DevicePath:          trimmedPath,
		Model:               devDesc.Model,
		IOCTLSerial:         devDesc.Serial,
		UniqueID:            uniqueID,
		UniqueIDs:           uniqueIDs,
		IOCTLCapacityBytes:  capacityBytes,
		LogicalSectorBytes:  logicalSector,
		PhysicalSectorBytes: physicalSector,
		Bus:                 devDesc.Bus,
		RemovableMedia:      devDesc.RemovableMedia,
		IncursSeekPenalty:   seekPenalty,
		NVMeSanicap:         nvmeSanicap,
		ATAWord217:          ataWord217,
		ATAWord59:           ataWord59,
	}
	return probe, nil
}

func parseDiskNumber(devicePath string) uint32 {
	upper := strings.ToUpper(strings.TrimSpace(devicePath))
	const prefix = `\\.\PHYSICALDRIVE`
	if strings.HasPrefix(upper, prefix) {
		if n, err := strconv.ParseUint(upper[len(prefix):], 10, 32); err == nil {
			return uint32(n)
		}
	}
	return 0
}

func queryLengthInfo(handle windows.Handle) (uint64, error) {
	var info getLengthInformation
	var returned uint32
	err := windows.DeviceIoControl(
		handle,
		ioctlDiskGetLengthInfo,
		nil,
		0,
		(*byte)(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
		&returned,
		nil,
	)
	if err != nil {
		return 0, err
	}
	if info.Length <= 0 {
		return 0, fmt.Errorf("non-positive length %d", info.Length)
	}
	return uint64(info.Length), nil
}

func queryDriveGeometryEx(handle windows.Handle) (diskGeometryEx, error) {
	var geom diskGeometryEx
	var returned uint32
	err := windows.DeviceIoControl(
		handle,
		ioctlDiskGetDriveGeometryEx,
		nil,
		0,
		(*byte)(unsafe.Pointer(&geom)),
		uint32(unsafe.Sizeof(geom)),
		&returned,
		nil,
	)
	return geom, err
}

type deviceDescriptorInfo struct {
	Model          string
	Serial         string
	Bus            BusType
	RemovableMedia bool
}

func queryStorageDeviceDescriptor(handle windows.Handle) (deviceDescriptorInfo, error) {
	query := storagePropertyQuery{
		PropertyID: storageDeviceProperty,
		QueryType:  storagePropertyStandardQuery,
	}

	buf := make([]byte, 4096)
	var returned uint32
	err := windows.DeviceIoControl(
		handle,
		ioctlStorageQueryProperty,
		(*byte)(unsafe.Pointer(&query)),
		uint32(unsafe.Sizeof(query)),
		&buf[0],
		uint32(len(buf)),
		&returned,
		nil,
	)
	if err != nil {
		return deviceDescriptorInfo{Bus: BusUnknown}, err
	}
	headerSize := uint32(unsafe.Sizeof(storageDeviceDescriptorHeader{}))
	if returned < headerSize {
		return deviceDescriptorInfo{Bus: BusUnknown}, fmt.Errorf("short StorageDeviceDescriptor (%d bytes)", returned)
	}

	hdr := (*storageDeviceDescriptorHeader)(unsafe.Pointer(&buf[0]))
	if hdr.Size > uint32(len(buf)) && hdr.Size <= 65536 {
		buf = make([]byte, hdr.Size)
		returned = 0
		if retryErr := windows.DeviceIoControl(
			handle,
			ioctlStorageQueryProperty,
			(*byte)(unsafe.Pointer(&query)),
			uint32(unsafe.Sizeof(query)),
			&buf[0],
			uint32(len(buf)),
			&returned,
			nil,
		); retryErr != nil || returned < headerSize {
			return deviceDescriptorInfo{Bus: BusUnknown}, retryErr
		}
		hdr = (*storageDeviceDescriptorHeader)(unsafe.Pointer(&buf[0]))
	}

	validLen := returned
	if hdr.Size > 0 && hdr.Size < validLen {
		validLen = hdr.Size
	}

	vendor := readCString(buf[:validLen], hdr.VendorIDOffset, headerSize)
	product := readCString(buf[:validLen], hdr.ProductIDOffset, headerSize)
	serial := readCString(buf[:validLen], hdr.SerialNumberOffset, headerSize)

	return deviceDescriptorInfo{
		Model:          combineVendorProduct(vendor, product),
		Serial:         serial,
		Bus:            mapWindowsBusType(uint16(hdr.BusType)),
		RemovableMedia: hdr.RemovableMedia != 0,
	}, nil
}

// QueryStorageDeviceIDs queries StorageDeviceIdProperty (VPD Page 0x83) on an
// open physical disk handle and returns device-associated hardware unique IDs.
func QueryStorageDeviceIDs(handle windows.Handle) []string {
	return QueryStorageDeviceIDsWithProperty(handle, storageDeviceIDProperty)
}

// QueryStorageDeviceIDsWithProperty queries IOCTL_STORAGE_QUERY_PROPERTY with
// the supplied PropertyID for a STORAGE_DEVICE_ID_DESCRIPTOR, retrying up to
// 65536 bytes when the reported descriptor size exceeds the initial 4096 buffer.
func QueryStorageDeviceIDsWithProperty(handle windows.Handle, propertyID uint32) []string {
	query := storagePropertyQuery{
		PropertyID: propertyID,
		QueryType:  storagePropertyStandardQuery,
	}
	buf := make([]byte, 4096)
	var returned uint32
	err := windows.DeviceIoControl(
		handle,
		ioctlStorageQueryProperty,
		(*byte)(unsafe.Pointer(&query)),
		uint32(unsafe.Sizeof(query)),
		&buf[0],
		uint32(len(buf)),
		&returned,
		nil,
	)
	if (err != nil && !errors.Is(err, windows.ERROR_MORE_DATA)) || returned < 12 {
		return nil
	}

	descSize := binary.LittleEndian.Uint32(buf[4:8])
	if descSize > uint32(len(buf)) {
		retryLen := descSize
		if retryLen > 65536 {
			retryLen = 65536
		}
		buf = make([]byte, retryLen)
		returned = 0
		retryErr := windows.DeviceIoControl(
			handle,
			ioctlStorageQueryProperty,
			(*byte)(unsafe.Pointer(&query)),
			uint32(unsafe.Sizeof(query)),
			&buf[0],
			uint32(len(buf)),
			&returned,
			nil,
		)
		if (retryErr != nil && !(retryLen == 65536 && errors.Is(retryErr, windows.ERROR_MORE_DATA))) || returned < 12 {
			return nil
		}
	}

	validLen := int(returned)
	if validLen > len(buf) {
		validLen = len(buf)
	}
	return ParseStorageDeviceIDDescriptor(buf[:validLen])
}

func readCString(buf []byte, offset uint32, minOffset uint32) string {
	if offset < minOffset || int(offset) >= len(buf) {
		return ""
	}
	end := int(offset)
	for end < len(buf) && buf[end] != 0 {
		end++
	}
	return strings.TrimSpace(string(buf[offset:end]))
}

func combineVendorProduct(vendor string, product string) string {
	v := strings.TrimSpace(vendor)
	p := strings.TrimSpace(product)
	switch {
	case v == "":
		return p
	case p == "":
		return v
	case strings.HasPrefix(strings.ToLower(p), strings.ToLower(v)):
		return p
	default:
		return v + " " + p
	}
}

func queryAccessAlignment(handle windows.Handle) (logical uint32, physical uint32, err error) {
	query := storagePropertyQuery{
		PropertyID: storageAccessAlignmentProperty,
		QueryType:  storagePropertyStandardQuery,
	}
	var desc storageAccessAlignmentDescriptor
	var returned uint32
	err = windows.DeviceIoControl(
		handle,
		ioctlStorageQueryProperty,
		(*byte)(unsafe.Pointer(&query)),
		uint32(unsafe.Sizeof(query)),
		(*byte)(unsafe.Pointer(&desc)),
		uint32(unsafe.Sizeof(desc)),
		&returned,
		nil,
	)
	if err != nil {
		return 0, 0, err
	}
	if returned < uint32(unsafe.Sizeof(desc)) {
		return 0, 0, fmt.Errorf("short StorageAccessAlignmentDescriptor (%d bytes)", returned)
	}
	return desc.BytesPerLogicalSector, desc.BytesPerPhysicalSector, nil
}

func querySeekPenalty(handle windows.Handle) *bool {
	query := storagePropertyQuery{
		PropertyID: storageDeviceSeekPenaltyProperty,
		QueryType:  storagePropertyStandardQuery,
	}
	var desc deviceSeekPenaltyDescriptor
	var returned uint32
	err := windows.DeviceIoControl(
		handle,
		ioctlStorageQueryProperty,
		(*byte)(unsafe.Pointer(&query)),
		uint32(unsafe.Sizeof(query)),
		(*byte)(unsafe.Pointer(&desc)),
		uint32(unsafe.Sizeof(desc)),
		&returned,
		nil,
	)
	if err != nil || returned < uint32(unsafe.Sizeof(desc)) {
		return nil
	}
	val := desc.IncursSeekPenalty != 0
	return &val
}

func queryProtocolSpecificIdentify(
	handle windows.Handle,
	propertyID uint32,
	protocolType uint32,
	dataType uint32,
	requestValue uint32,
	payloadLen int,
) ([]byte, bool) {
	headerLen := int(unsafe.Sizeof(storageProtocolQueryHeader{}))
	specLen := int(unsafe.Sizeof(storageProtocolSpecificData{}))
	totalLen := headerLen + specLen + payloadLen

	buf := make([]byte, totalLen)
	hdr := (*storageProtocolQueryHeader)(unsafe.Pointer(&buf[0]))
	hdr.PropertyID = propertyID
	hdr.QueryType = storagePropertyStandardQuery

	spec := (*storageProtocolSpecificData)(unsafe.Pointer(&buf[headerLen]))
	spec.ProtocolType = protocolType
	spec.DataType = dataType
	spec.ProtocolDataRequestValue = requestValue
	spec.ProtocolDataOffset = uint32(specLen)
	spec.ProtocolDataLength = uint32(payloadLen)

	var returned uint32
	err := windows.DeviceIoControl(
		handle,
		ioctlStorageQueryProperty,
		&buf[0],
		uint32(len(buf)),
		&buf[0],
		uint32(len(buf)),
		&returned,
		nil,
	)
	if err != nil || int(returned) < headerLen+specLen {
		return nil, false
	}

	outSpec := (*storageProtocolSpecificData)(unsafe.Pointer(&buf[headerLen]))
	if outSpec.ProtocolDataOffset < uint32(specLen) || outSpec.ProtocolDataLength == 0 {
		return nil, false
	}
	start := headerLen + int(outSpec.ProtocolDataOffset)
	end := start + int(outSpec.ProtocolDataLength)
	if start < headerLen+specLen || end > int(returned) || end > len(buf) {
		return nil, false
	}
	return buf[start:end], true
}

func queryNVMeSanicap(handle windows.Handle) (uint32, bool) {
	payload, ok := queryProtocolSpecificIdentify(
		handle,
		storageDeviceProtocolSpecificProperty,
		protocolTypeNvme,
		nvmeDataTypeIdentify,
		nvmeIdentifyCNSController,
		nvmeIdentifySize,
	)
	if !ok {
		payload, ok = queryProtocolSpecificIdentify(
			handle,
			storageAdapterProtocolSpecificProp,
			protocolTypeNvme,
			nvmeDataTypeIdentify,
			nvmeIdentifyCNSController,
			nvmeIdentifySize,
		)
	}
	if !ok || len(payload) < 332 {
		return 0, false
	}
	return binary.LittleEndian.Uint32(payload[328:332]), true
}

func queryATAIdentifyWords(handle windows.Handle) (word59 uint16, word217 uint16, ok bool) {
	payload, ok := queryProtocolSpecificIdentify(
		handle,
		storageDeviceProtocolSpecificProperty,
		protocolTypeAta,
		ataDataTypeIdentify,
		0,
		ataIdentifySize,
	)
	if !ok || len(payload) < ataIdentifySize {
		return 0, 0, false
	}
	word59 = binary.LittleEndian.Uint16(payload[59*2 : 59*2+2])
	word217 = binary.LittleEndian.Uint16(payload[217*2 : 217*2+2])
	return word59, word217, true
}

func mapWindowsBusType(bus uint16) BusType {
	switch bus {
	case 3, 11:
		return BusSATA
	case 7:
		return BusUSB
	case 8:
		return BusRAID
	case 10:
		return BusSAS
	case 16:
		return BusSpaces
	case 17:
		return BusNVMe
	default:
		return BusUnknown
	}
}

func classifyCOMInitCode(code uintptr) (uninit bool, ok bool) {
	switch uint32(code) {
	case uint32(hrSFalse):
		return true, true
	case uint32(hrRPCChangedMode):
		return false, true
	default:
		return false, false
	}
}

func withCOM(fn func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED)
	if err != nil {
		var oleErr *ole.OleError
		if errors.As(err, &oleErr) {
			uninit, ok := classifyCOMInitCode(oleErr.Code())
			if !ok {
				return fmt.Errorf("CoInitializeEx: %w", err)
			}
			if uninit {
				defer ole.CoUninitialize()
			}
		} else {
			return fmt.Errorf("CoInitializeEx: %w", err)
		}
	} else {
		defer ole.CoUninitialize()
	}

	return fn()
}

func connectWMIService(locator *ole.IDispatch, namespace string) (*ole.IDispatch, error) {
	serviceVar, err := oleutil.CallMethod(locator, "ConnectServer", nil, namespace)
	if err != nil {
		return nil, fmt.Errorf("ConnectServer(%s): %w", namespace, err)
	}
	defer serviceVar.Clear()

	svc := serviceVar.ToIDispatch()
	if svc == nil {
		return nil, fmt.Errorf("ConnectServer(%s): nil IDispatch", namespace)
	}
	svc.AddRef()
	return svc, nil
}

func execWMIQuery(ctx context.Context, svc *ole.IDispatch, wql string, fn func(item *ole.IDispatch) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	resultVar, err := oleutil.CallMethod(svc, "ExecQuery", wql)
	if err != nil {
		return fmt.Errorf("ExecQuery(%q): %w", wql, err)
	}
	defer resultVar.Clear()

	resultSet := resultVar.ToIDispatch()
	if resultSet == nil {
		return fmt.Errorf("ExecQuery(%q): nil result set", wql)
	}

	newEnumVar, err := oleutil.GetProperty(resultSet, "_NewEnum")
	if err != nil {
		return fmt.Errorf("_NewEnum: %w", err)
	}
	defer newEnumVar.Clear()

	unk := newEnumVar.ToIUnknown()
	if unk == nil {
		return errors.New("_NewEnum: nil IUnknown")
	}
	enum, err := unk.IEnumVARIANT(ole.IID_IEnumVariant)
	if err != nil {
		return fmt.Errorf("IEnumVARIANT: %w", err)
	}
	defer enum.Release()

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		itemVar, length, nextErr := enum.Next(1)
		if length == 0 {
			if nextErr != nil {
				var oleErr *ole.OleError
				if !errors.As(nextErr, &oleErr) || uint32(oleErr.Code()) != uint32(hrSFalse) {
					return fmt.Errorf("enum.Next: %w", nextErr)
				}
			}
			break
		}
		if nextErr != nil {
			_ = itemVar.Clear()
			return fmt.Errorf("enum.Next: %w", nextErr)
		}

		err := func() error {
			defer itemVar.Clear()
			item := itemVar.ToIDispatch()
			if item == nil {
				return nil
			}
			return fn(item)
		}()
		if err != nil {
			return err
		}
	}
	return nil
}

func collectWMIDisks(ctx context.Context) (map[uint32]*wmiDiskRecord, error) {
	records := make(map[uint32]*wmiDiskRecord)
	volumesByPath := make(map[string]wmiVolumeRecord)
	volumesByLetter := make(map[string]wmiVolumeRecord)

	ensureDisk := func(num uint32) *wmiDiskRecord {
		rec, ok := records[num]
		if !ok {
			rec = &wmiDiskRecord{DiskNumber: num, Bus: BusUnknown}
			records[num] = rec
		}
		return rec
	}

	err := withCOM(func() error {
		unknown, err := oleutil.CreateObject("WbemScripting.SWbemLocator")
		if err != nil {
			return fmt.Errorf("create WbemScripting.SWbemLocator: %w", err)
		}
		defer unknown.Release()

		locator, err := unknown.QueryInterface(ole.IID_IDispatch)
		if err != nil {
			return fmt.Errorf("query SWbemLocator IDispatch: %w", err)
		}
		defer locator.Release()

		storageSvc, err := connectWMIService(locator, `root\Microsoft\Windows\Storage`)
		if err != nil {
			return err
		}
		defer storageSvc.Release()

		cimv2Svc, err := connectWMIService(locator, `root\cimv2`)
		if err != nil {
			return err
		}
		defer cimv2Svc.Release()

		if err := execWMIQuery(ctx, storageSvc,
			"SELECT DeviceId, FriendlyName, Model, SerialNumber, UniqueId, Size, BusType, MediaType, SpindleSpeed FROM MSFT_PhysicalDisk",
			func(item *ole.IDispatch) error {
				numStr, ok := wmiGetString(item, "DeviceId")
				if !ok {
					return nil
				}
				num64, parseErr := strconv.ParseUint(strings.TrimSpace(numStr), 10, 32)
				if parseErr != nil {
					return nil
				}
				rec := ensureDisk(uint32(num64))

				if model, ok := wmiGetString(item, "Model"); ok && model != "" {
					rec.Model = model
				}
				if friendly, ok := wmiGetString(item, "FriendlyName"); ok && friendly != "" && rec.Model == "" {
					rec.Model = friendly
				}
				if serial, ok := wmiGetString(item, "SerialNumber"); ok && serial != "" {
					rec.WMISerial = serial
				}
				if uid, ok := wmiGetString(item, "UniqueId"); ok && uid != "" {
					rec.UniqueID = uid
				}
				if size, ok := wmiGetUint64(item, "Size"); ok && size > 0 {
					rec.WMICapacityBytes = size
				}
				if busVal, ok := wmiGetUint16(item, "BusType"); ok {
					rec.Bus = mapWindowsBusType(busVal)
				}
				if mediaVal, ok := wmiGetUint16(item, "MediaType"); ok {
					rec.WMIMediaType = mediaVal
				}
				if rpm, ok := wmiGetUint32(item, "SpindleSpeed"); ok && rpm != math.MaxUint32 {
					rec.SpindleSpeed = rpm
				}
				return nil
			}); err != nil {
			return err
		}

		if err := execWMIQuery(ctx, storageSvc,
			"SELECT Number, FriendlyName, Model, SerialNumber, UniqueId, Size, LogicalSectorSize, PhysicalSectorSize, BusType, IsReadOnly, IsOffline FROM MSFT_Disk",
			func(item *ole.IDispatch) error {
				num, ok := wmiGetUint32(item, "Number")
				if !ok {
					return nil
				}
				rec := ensureDisk(num)

				if friendly, ok := wmiGetString(item, "FriendlyName"); ok && friendly != "" && rec.Model == "" {
					rec.Model = friendly
				}
				if model, ok := wmiGetString(item, "Model"); ok && model != "" {
					rec.Model = model
				}
				if serial, ok := wmiGetString(item, "SerialNumber"); ok && serial != "" {
					rec.WMISerial = serial
				}
				if uid, ok := wmiGetString(item, "UniqueId"); ok && uid != "" {
					rec.UniqueID = uid
				}
				if size, ok := wmiGetUint64(item, "Size"); ok && size > 0 {
					rec.WMICapacityBytes = size
				}
				if ls, ok := wmiGetUint32(item, "LogicalSectorSize"); ok && ls > 0 {
					rec.LogicalSectorBytes = ls
				}
				if ps, ok := wmiGetUint32(item, "PhysicalSectorSize"); ok && ps > 0 {
					rec.PhysicalSectorBytes = ps
				}
				if busVal, ok := wmiGetUint16(item, "BusType"); ok && rec.Bus == BusUnknown {
					rec.Bus = mapWindowsBusType(busVal)
				}
				if ro, ok := wmiGetBool(item, "IsReadOnly"); ok {
					rec.IsReadOnly = ro
				}
				if off, ok := wmiGetBool(item, "IsOffline"); ok {
					rec.IsOffline = off
				}
				return nil
			}); err != nil {
			return err
		}

		if err := execWMIQuery(ctx, storageSvc,
			"SELECT Path, DriveLetter, FileSystemLabel, FileSystem, Size FROM MSFT_Volume",
			func(item *ole.IDispatch) error {
				path, _ := wmiGetString(item, "Path")
				letter := wmiGetDriveLetter(item, "DriveLetter")
				label, _ := wmiGetString(item, "FileSystemLabel")
				fs, _ := wmiGetString(item, "FileSystem")
				size, _ := wmiGetUint64(item, "Size")

				vol := wmiVolumeRecord{
					GUID:       path,
					MountPoint: letter,
					Label:      label,
					FileSystem: fs,
					SizeBytes:  size,
				}
				if norm := normalizeVolumePath(path); norm != "" {
					volumesByPath[norm] = vol
				}
				if letter != "" {
					volumesByLetter[strings.ToUpper(letter)] = vol
				}
				return nil
			}); err != nil {
			return err
		}

		if err := execWMIQuery(ctx, storageSvc,
			"SELECT DiskNumber, PartitionNumber, DriveLetter, AccessPaths, GptType, MbrType, IsBoot, IsSystem, IsActive, Size FROM MSFT_Partition",
			func(item *ole.IDispatch) error {
				diskNum, ok := wmiGetUint32(item, "DiskNumber")
				if !ok {
					return nil
				}
				rec := ensureDisk(diskNum)

				partNum, _ := wmiGetUint32(item, "PartitionNumber")
				letter := wmiGetDriveLetter(item, "DriveLetter")
				accessPaths := wmiGetStringArray(item, "AccessPaths")
				gptType, _ := wmiGetString(item, "GptType")
				mbrType, _ := wmiGetUint16(item, "MbrType")
				isBoot, _ := wmiGetBool(item, "IsBoot")
				isSystem, _ := wmiGetBool(item, "IsSystem")
				isActive, _ := wmiGetBool(item, "IsActive")
				partSize, _ := wmiGetUint64(item, "Size")

				summary := buildPartitionVolumeSummary(
					partNum, letter, accessPaths, gptType, mbrType,
					isBoot, isSystem, isActive, partSize,
					volumesByPath, volumesByLetter,
				)
				rec.Volumes = append(rec.Volumes, summary)
				return nil
			}); err != nil {
			return err
		}

		if err := execWMIQuery(ctx, cimv2Svc,
			"SELECT Index, PNPDeviceID, Model, Size, MediaType FROM Win32_DiskDrive",
			func(item *ole.IDispatch) error {
				idx, ok := wmiGetUint32(item, "Index")
				if !ok {
					return nil
				}
				rec, exists := records[idx]
				if !exists {
					rec = ensureDisk(idx)
				}
				if pnpID, ok := wmiGetString(item, "PNPDeviceID"); ok && pnpID != "" {
					rec.PnPDeviceID = resolveUSBParentPnPID(pnpID, rec.Bus == BusUSB)
				}
				if rec.Model == "" {
					if model, ok := wmiGetString(item, "Model"); ok && model != "" {
						rec.Model = model
					}
				}
				if rec.WMICapacityBytes == 0 {
					if size, ok := wmiGetUint64(item, "Size"); ok && size > 0 {
						rec.WMICapacityBytes = size
					}
				}
				if mediaType, ok := wmiGetString(item, "MediaType"); ok && strings.Contains(strings.ToLower(mediaType), "removable") {
					rec.RemovableMedia = true
				}
				return nil
			}); err != nil {
			return err
		}

		return nil
	})
	if err != nil {
		return nil, err
	}
	return records, nil
}

func isRootDriveLetterAccessPath(trimmed string) bool {
	if len(trimmed) < 2 || trimmed[1] != ':' {
		return false
	}
	ch := trimmed[0]
	isAlpha := (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z')
	if !isAlpha {
		return false
	}
	return len(trimmed) == 2 || (len(trimmed) == 3 && trimmed[2] == '\\')
}

func parsePartitionAccessPaths(initialLetter string, accessPaths []string) (driveLetter string, mountPoint string, guidPath string) {
	trimmedInitial := strings.TrimSpace(initialLetter)
	if isRootDriveLetterAccessPath(trimmedInitial) {
		driveLetter = strings.ToUpper(trimmedInitial[:2]) + `\`
	}

	var dirMount string
	for _, ap := range accessPaths {
		trimmed := strings.TrimSpace(ap)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(trimmed), `\\?\volume{`) {
			guidPath = trimmed
		} else if isRootDriveLetterAccessPath(trimmed) {
			if driveLetter == "" {
				driveLetter = strings.ToUpper(trimmed[:2]) + `\`
			}
		} else if dirMount == "" {
			dirMount = trimmed
		}
	}

	mountPoint = driveLetter
	if mountPoint == "" {
		mountPoint = dirMount
	}
	return driveLetter, mountPoint, guidPath
}

func buildPartitionVolumeSummary(
	partNum uint32,
	letter string,
	accessPaths []string,
	gptType string,
	mbrType uint16,
	isBoot bool,
	isSystem bool,
	isActive bool,
	partSize uint64,
	volumesByPath map[string]wmiVolumeRecord,
	volumesByLetter map[string]wmiVolumeRecord,
) VolumeSummary {
	var matched wmiVolumeRecord
	var found bool

	driveLetter, mountPoint, guidPath := parsePartitionAccessPaths(letter, accessPaths)
	for _, ap := range accessPaths {
		trimmed := strings.TrimSpace(ap)
		if trimmed == "" {
			continue
		}
		if vol, ok := volumesByPath[normalizeVolumePath(trimmed)]; ok {
			matched = vol
			found = true
			break
		}
	}
	if !found && driveLetter != "" {
		if vol, ok := volumesByLetter[strings.ToUpper(driveLetter)]; ok {
			matched = vol
			found = true
		}
	}

	out := VolumeSummary{
		GUID:       guidPath,
		MountPoint: mountPoint,
		SizeBytes:  partSize,
		Role:       classifyPartitionRole(partNum, gptType, mbrType, isBoot, isSystem, isActive),
	}
	if found {
		if matched.GUID != "" {
			out.GUID = matched.GUID
		}
		if matched.MountPoint != "" && (out.MountPoint == "" || driveLetter != "") {
			out.MountPoint = matched.MountPoint
		}
		out.Label = matched.Label
		out.FileSystem = matched.FileSystem
		if matched.SizeBytes > 0 {
			out.SizeBytes = matched.SizeBytes
		}
	}
	return out
}

func classifyPartitionRole(partNum uint32, gptType string, mbrType uint16, isBoot bool, isSystem bool, isActive bool) string {
	upperGPT := strings.ToUpper(strings.TrimSpace(gptType))
	switch upperGPT {
	case gptTypeEFI:
		return "EFI System Partition"
	case gptTypeRecovery:
		return "Recovery"
	case gptTypeMSR:
		return "Microsoft Reserved"
	}
	if mbrType == 0x27 {
		return "Recovery"
	}
	if isSystem || isBoot || isActive {
		return "Boot / System"
	}
	if partNum > 0 {
		return fmt.Sprintf("Partition %d", partNum)
	}
	return "Data"
}

func normalizeVolumePath(p string) string {
	return strings.TrimRight(strings.ToUpper(strings.TrimSpace(p)), `\`)
}

// resolveUSBParentPnPID walks PnP device parents via cfgmgr32 when a USB drive's
// disk node is USBSTOR\... or SCSI\... without VID_xxxx&PID_yyyy directly present.
func resolveUSBParentPnPID(pnpID string, isUSB bool) string {
	if !isUSB || ParseUSBVidPid(pnpID) != "" {
		return pnpID
	}
	if procCMLocateDevNodeW.Find() != nil || procCMGetParent.Find() != nil || procCMGetDeviceIDW.Find() != nil {
		return pnpID
	}

	currPtr, err := windows.UTF16PtrFromString(pnpID)
	if err != nil {
		return pnpID
	}
	var devInst uint32
	r, _, _ := procCMLocateDevNodeW.Call(uintptr(unsafe.Pointer(&devInst)), uintptr(unsafe.Pointer(currPtr)), 0)
	if r != 0 {
		return pnpID
	}

	for depth := 0; depth < 4; depth++ {
		var parentInst uint32
		r, _, _ = procCMGetParent.Call(uintptr(unsafe.Pointer(&parentInst)), uintptr(devInst), 0)
		if r != 0 || parentInst == 0 {
			break
		}
		buf := make([]uint16, 512)
		r, _, _ = procCMGetDeviceIDW.Call(uintptr(parentInst), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
		if r == 0 {
			parentID := windows.UTF16ToString(buf)
			if ParseUSBVidPid(parentID) != "" {
				return parentID
			}
		}
		devInst = parentInst
	}
	return pnpID
}

func wmiGetString(item *ole.IDispatch, prop string) (string, bool) {
	v, err := oleutil.GetProperty(item, prop)
	if err != nil || v == nil {
		return "", false
	}
	defer v.Clear()
	if v.VT == ole.VT_NULL || v.VT == ole.VT_EMPTY {
		return "", false
	}
	if v.VT == ole.VT_BSTR {
		return strings.TrimSpace(v.ToString()), true
	}
	val := v.Value()
	if val == nil {
		return "", false
	}
	return strings.TrimSpace(fmt.Sprint(val)), true
}

func wmiGetDriveLetter(item *ole.IDispatch, prop string) string {
	v, err := oleutil.GetProperty(item, prop)
	if err != nil || v == nil {
		return ""
	}
	defer v.Clear()
	if v.VT == ole.VT_NULL || v.VT == ole.VT_EMPTY {
		return ""
	}

	switch val := v.Value().(type) {
	case string:
		s := strings.TrimSpace(val)
		if len(s) == 1 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) {
			return strings.ToUpper(s) + `:\`
		}
		if len(s) >= 2 && s[1] == ':' {
			return strings.ToUpper(s[:2]) + `\`
		}
		return ""
	case int16:
		return formatLetterRune(rune(val))
	case uint16:
		return formatLetterRune(rune(val))
	case int32:
		return formatLetterRune(rune(val))
	case uint32:
		return formatLetterRune(rune(val))
	case uint8:
		return formatLetterRune(rune(val))
	case int8:
		return formatLetterRune(rune(val))
	default:
		return ""
	}
}

func formatLetterRune(r rune) string {
	if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
		s := string(utf16.Decode([]uint16{uint16(r)}))
		return strings.ToUpper(s) + `:\`
	}
	return ""
}

func wmiGetStringArray(item *ole.IDispatch, prop string) []string {
	v, err := oleutil.GetProperty(item, prop)
	if err != nil || v == nil {
		return nil
	}
	defer v.Clear()
	if v.VT == ole.VT_NULL || v.VT == ole.VT_EMPTY {
		return nil
	}
	arr := v.ToArray()
	if arr == nil || arr.Array == nil {
		return nil
	}
	return stringsFromVariantValues(arr.ToValueArray())
}

func stringsFromVariantValues(values []any) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, raw := range values {
		if s, ok := raw.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func wmiGetBool(item *ole.IDispatch, prop string) (bool, bool) {
	v, err := oleutil.GetProperty(item, prop)
	if err != nil || v == nil {
		return false, false
	}
	defer v.Clear()
	if v.VT == ole.VT_NULL || v.VT == ole.VT_EMPTY {
		return false, false
	}
	b, ok := v.Value().(bool)
	return b, ok
}

func wmiGetUint16(item *ole.IDispatch, prop string) (uint16, bool) {
	u, ok := wmiGetUint64(item, prop)
	if !ok || u > math.MaxUint16 {
		return 0, false
	}
	return uint16(u), true
}

func wmiGetUint32(item *ole.IDispatch, prop string) (uint32, bool) {
	u, ok := wmiGetUint64(item, prop)
	if !ok || u > math.MaxUint32 {
		return 0, false
	}
	return uint32(u), true
}

func wmiGetUint64(item *ole.IDispatch, prop string) (uint64, bool) {
	v, err := oleutil.GetProperty(item, prop)
	if err != nil || v == nil {
		return 0, false
	}
	defer v.Clear()
	if v.VT == ole.VT_NULL || v.VT == ole.VT_EMPTY {
		return 0, false
	}

	switch val := v.Value().(type) {
	case uint64:
		return val, true
	case int64:
		if val < 0 {
			return 0, false
		}
		return uint64(val), true
	case uint32:
		return uint64(val), true
	case int32:
		if val < 0 {
			return 0, false
		}
		return uint64(val), true
	case uint16:
		return uint64(val), true
	case int16:
		if val < 0 {
			return 0, false
		}
		return uint64(val), true
	case uint8:
		return uint64(val), true
	case int8:
		if val < 0 {
			return 0, false
		}
		return uint64(val), true
	case uint:
		return uint64(val), true
	case int:
		if val < 0 {
			return 0, false
		}
		return uint64(val), true
	case string:
		u, parseErr := strconv.ParseUint(strings.TrimSpace(val), 10, 64)
		if parseErr != nil {
			return 0, false
		}
		return u, true
	default:
		return 0, false
	}
}

//go:build windows

package wipeengine

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"unsafe"

	"cleanslate/internal/discovery"

	"golang.org/x/sys/windows"
)

const (
	// WDK CTL_CODE(DeviceType, Function, Method, Access):
	// ((DeviceType) << 16) | ((Access) << 14) | ((Function) << 2) | (Method)

	// IOCTL_STORAGE_REINITIALIZE_MEDIA = CTL_CODE(IOCTL_STORAGE_BASE=0x2D, 0x0590, METHOD_BUFFERED=0, FILE_READ_ACCESS|FILE_WRITE_ACCESS=3)
	// = (0x2D << 16) | (3 << 14) | (0x0590 << 2) | 0 = 0x002DD640
	ioctlStorageReinitializeMedia uint32 = (0x2D << 16) | (3 << 14) | (0x0590 << 2) | 0

	// FSCTL_ALLOW_EXTENDED_DASD_IO = CTL_CODE(FILE_DEVICE_FILE_SYSTEM=0x09, 32, METHOD_NEITHER=3, FILE_ANY_ACCESS=0)
	// = (0x09 << 16) | (0 << 14) | (32 << 2) | 3 = 0x00090083
	fsctlAllowExtendedDasdIO uint32 = (0x09 << 16) | (0 << 14) | (32 << 2) | 3

	// IOCTL_DISK_IS_WRITABLE = CTL_CODE(IOCTL_DISK_BASE=0x07, 0x0009, METHOD_BUFFERED=0, FILE_ANY_ACCESS=0) = 0x00070024
	ioctlDiskIsWritable uint32 = (0x07 << 16) | (0 << 14) | (0x0009 << 2) | 0

	ioctlDiskGetLengthInfo      uint32 = 0x0007405C
	ioctlDiskGetDriveGeometryEx uint32 = 0x000700A0
	ioctlStorageQueryProperty   uint32 = 0x002D1400

	storagePropertyStandardQuery   uint32 = 0
	storageDeviceProperty          uint32 = 0
	storageDeviceIDProperty        uint32 = 1
	storageAccessAlignmentProperty uint32 = 6

	storageSanitizeMethodDefault     uint32 = 0
	storageSanitizeMethodBlockErase  uint32 = 1
	storageSanitizeMethodCryptoErase uint32 = 2
)

var (
	modKernel32          = windows.NewLazySystemDLL("kernel32.dll")
	procSetFilePointerEx = modKernel32.NewProc("SetFilePointerEx")
)

type storageReinitializeMedia struct {
	Version          uint32
	Size             uint32
	TimeoutInSeconds uint32
	SanitizeOption   uint32
}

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

type windowsBufferAllocator struct{}

func newDefaultBufferAllocator() BufferAllocator {
	return &windowsBufferAllocator{}
}

// Alloc allocates a page-aligned read/write region via Windows VirtualAlloc
// so unbuffered I/O alignment rules are guaranteed, and returns an idempotent
// release closure calling VirtualFree(MEM_RELEASE).
func (a *windowsBufferAllocator) Alloc(size int) ([]byte, func(), error) {
	if size <= 0 {
		return nil, nil, fmt.Errorf("allocation size must be > 0, got %d", size)
	}
	addr, err := windows.VirtualAlloc(
		0,
		uintptr(size),
		windows.MEM_COMMIT|windows.MEM_RESERVE,
		windows.PAGE_READWRITE,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("VirtualAlloc(%d): %w", size, err)
	}
	if addr == 0 {
		return nil, nil, fmt.Errorf("VirtualAlloc(%d): returned null pointer", size)
	}

	// Copy the OS-returned virtual address through *unsafe.Pointer so go vet
	// does not flag a Go heap uintptr-to-unsafe.Pointer conversion.
	ptr := *(*unsafe.Pointer)(unsafe.Pointer(&addr))
	buf := unsafe.Slice((*byte)(ptr), size)

	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = windows.VirtualFree(addr, 0, windows.MEM_RELEASE)
		})
	}
	return buf, release, nil
}

type windowsRawDisk struct {
	mu                 sync.Mutex
	path               string
	handle             windows.Handle
	sizeBytes          uint64
	logicalSectorBytes uint32
	closed             bool
}

// OpenRawDiskWindows opens a raw physical drive with FILE_FLAG_NO_BUFFERING |
// FILE_FLAG_WRITE_THROUGH and verifies capacity and hardware identity directly
// on the opened handle before returning.
func OpenRawDiskWindows(devicePath string, expected discovery.StableIdentity) (RawDisk, error) {
	trimmedPath := strings.TrimSpace(devicePath)
	if trimmedPath == "" {
		return nil, errors.New("device path must not be empty")
	}
	if expected.CapacityBytes == 0 {
		return nil, errors.New("expected drive capacity must be > 0 bytes")
	}
	if expected.DisplaySerial() == "" {
		return nil, errors.New("expected stable identity must include serial or unique ID")
	}

	pathPtr, err := windows.UTF16PtrFromString(trimmedPath)
	if err != nil {
		return nil, fmt.Errorf("encode device path %q: %w", trimmedPath, err)
	}

	handle, err := windows.CreateFile(
		pathPtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_NO_BUFFERING|windows.FILE_FLAG_WRITE_THROUGH,
		0,
	)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		handle, err = windows.CreateFile(
			pathPtr,
			windows.GENERIC_READ|windows.GENERIC_WRITE,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_FLAG_NO_BUFFERING|windows.FILE_FLAG_WRITE_THROUGH,
			0,
		)
	}
	if err != nil {
		return nil, classifyWindowsErr("CreateFile("+trimmedPath+")", err)
	}

	keepOpen := false
	defer func() {
		if !keepOpen {
			_ = windows.CloseHandle(handle)
		}
	}()

	var returned uint32
	if dasdErr := windows.DeviceIoControl(handle, fsctlAllowExtendedDasdIO, nil, 0, nil, 0, &returned, nil); dasdErr != nil && isPlatformDisconnectError(dasdErr) {
		return nil, classifyWindowsErr("FSCTL_ALLOW_EXTENDED_DASD_IO", dasdErr)
	}

	if writeErr := windows.DeviceIoControl(handle, ioctlDiskIsWritable, nil, 0, nil, 0, &returned, nil); writeErr != nil {
		if isPlatformDisconnectError(writeErr) {
			return nil, classifyWindowsErr("IOCTL_DISK_IS_WRITABLE", writeErr)
		}
		if errors.Is(writeErr, windows.ERROR_WRITE_PROTECT) {
			return nil, fmt.Errorf("device %s is write-protected: %w", trimmedPath, writeErr)
		}
	}

	sizeBytes, err := queryLengthInfo(handle)
	if err != nil {
		return nil, classifyWindowsErr("IOCTL_DISK_GET_LENGTH_INFO", err)
	}

	logicalSector, err := queryLogicalSectorBytes(handle)
	if err != nil {
		return nil, classifyWindowsErr("query logical sector size", err)
	}
	if logicalSector == 0 {
		return nil, fmt.Errorf("device %s reported zero logical sector size", trimmedPath)
	}

	model, serial, bus, err := queryStorageDeviceDescriptor(handle)
	if err != nil {
		return nil, classifyWindowsErr("StorageDeviceProperty", err)
	}

	var uniqueIDs []string
	if strings.TrimSpace(serial) == "" && strings.TrimSpace(expected.UniqueID) != "" {
		uniqueIDs = queryStorageDeviceIDs(handle)
	}

	if err := verifyOpenedHandleIdentity(model, serial, bus, sizeBytes, uniqueIDs, expected, trimmedPath); err != nil {
		return nil, err
	}

	keepOpen = true
	return &windowsRawDisk{
		path:               trimmedPath,
		handle:             handle,
		sizeBytes:          sizeBytes,
		logicalSectorBytes: logicalSector,
	}, nil
}

func (d *windowsRawDisk) SizeBytes() uint64          { return d.sizeBytes }
func (d *windowsRawDisk) LogicalSectorBytes() uint32 { return d.logicalSectorBytes }

func (d *windowsRawDisk) WriteAt(p []byte, off int64) (int, error) {
	return d.seekAndTransfer("WriteFile", off, len(p), func(h windows.Handle) (uint32, error) {
		var written uint32
		err := windows.WriteFile(h, p, &written, nil)
		return written, err
	})
}

func (d *windowsRawDisk) ReadAt(p []byte, off int64) (int, error) {
	return d.seekAndTransfer("ReadFile", off, len(p), func(h windows.Handle) (uint32, error) {
		var readN uint32
		err := windows.ReadFile(h, p, &readN, nil)
		return readN, err
	})
}

func (d *windowsRawDisk) seekAndTransfer(
	op string,
	off int64,
	length int,
	fn func(h windows.Handle) (uint32, error),
) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative %s offset %d", op, off)
	}
	if length == 0 {
		return 0, nil
	}
	if uint64(length) > math.MaxUint32 {
		return 0, fmt.Errorf("%s length %d exceeds Win32 DWORD max", op, length)
	}
	if err := d.checkSectorAlignment(off, length); err != nil {
		return 0, err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.ensureOpenLocked(); err != nil {
		return 0, err
	}
	if err := setFilePointerEx(d.handle, off); err != nil {
		return 0, classifyWindowsErr("SetFilePointerEx", err)
	}
	done, err := fn(d.handle)
	if err != nil {
		return int(done), classifyWindowsErr(op, err)
	}
	return int(done), nil
}

func (d *windowsRawDisk) Flush() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.ensureOpenLocked(); err != nil {
		return err
	}
	if err := windows.FlushFileBuffers(d.handle); err != nil {
		return classifyWindowsErr("FlushFileBuffers", err)
	}
	return nil
}

func (d *windowsRawDisk) ReinitializeMedia(method discovery.SanitizeMethod, timeoutSec uint32, disallowUnrestrictedExit bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.ensureOpenLocked(); err != nil {
		return err
	}

	var returned uint32
	if method == discovery.SanitizeSATADefault {
		if err := windows.DeviceIoControl(d.handle, ioctlStorageReinitializeMedia, nil, 0, nil, 0, &returned, nil); err != nil {
			return classifyWindowsErr("IOCTL_STORAGE_REINITIALIZE_MEDIA", err)
		}
		return nil
	}

	payload, err := buildStorageReinitializeMedia(method, timeoutSec, disallowUnrestrictedExit)
	if err != nil {
		return err
	}
	if err := windows.DeviceIoControl(
		d.handle,
		ioctlStorageReinitializeMedia,
		(*byte)(unsafe.Pointer(&payload)),
		uint32(unsafe.Sizeof(payload)),
		nil,
		0,
		&returned,
		nil,
	); err != nil {
		return classifyWindowsErr("IOCTL_STORAGE_REINITIALIZE_MEDIA", err)
	}
	return nil
}

func (d *windowsRawDisk) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	handle := d.handle
	d.handle = windows.InvalidHandle
	d.mu.Unlock()

	if handle != 0 && handle != windows.InvalidHandle {
		return windows.CloseHandle(handle)
	}
	return nil
}

func (d *windowsRawDisk) ensureOpenLocked() error {
	if d.closed || d.handle == 0 || d.handle == windows.InvalidHandle {
		return fmt.Errorf("raw disk handle %s is closed", d.path)
	}
	return nil
}

func (d *windowsRawDisk) checkSectorAlignment(off int64, length int) error {
	sec := int64(d.logicalSectorBytes)
	if sec <= 0 {
		return errors.New("logical sector size must be > 0")
	}
	if off%sec != 0 {
		return fmt.Errorf("unaligned offset %d for %d-byte logical sector", off, sec)
	}
	if int64(length)%sec != 0 {
		return fmt.Errorf("unaligned transfer length %d for %d-byte logical sector", length, sec)
	}
	return nil
}

func buildStorageReinitializeMedia(method discovery.SanitizeMethod, timeoutSec uint32, disallowUnrestrictedExit bool) (storageReinitializeMedia, error) {
	var winMethod uint32
	switch method {
	case discovery.SanitizeDefault:
		winMethod = storageSanitizeMethodDefault
	case discovery.SanitizeBlockErase:
		winMethod = storageSanitizeMethodBlockErase
	case discovery.SanitizeCryptoErase:
		winMethod = storageSanitizeMethodCryptoErase
	default:
		return storageReinitializeMedia{}, fmt.Errorf("unsupported NVMe sanitize method %q", method)
	}

	opt := winMethod & 0x0F
	if disallowUnrestrictedExit {
		opt |= 1 << 4
	}
	sz := uint32(unsafe.Sizeof(storageReinitializeMedia{}))
	return storageReinitializeMedia{
		Version:          sz,
		Size:             sz,
		TimeoutInSeconds: timeoutSec,
		SanitizeOption:   opt,
	}, nil
}

func setFilePointerEx(handle windows.Handle, offset int64) error {
	if err := procSetFilePointerEx.Find(); err != nil {
		return err
	}
	var newPos int64
	r1, _, callErr := procSetFilePointerEx.Call(
		uintptr(handle),
		uintptr(offset),
		uintptr(unsafe.Pointer(&newPos)),
		uintptr(windows.FILE_BEGIN),
	)
	if r1 == 0 {
		if callErr != nil && callErr != windows.ERROR_SUCCESS {
			return callErr
		}
		return windows.GetLastError()
	}
	if newPos != offset {
		return fmt.Errorf("SetFilePointerEx moved to %d, want %d", newPos, offset)
	}
	return nil
}

func isPlatformDisconnectError(err error) bool {
	return errors.Is(err, windows.ERROR_DEVICE_NOT_CONNECTED) ||
		errors.Is(err, windows.ERROR_NO_SUCH_DEVICE) ||
		errors.Is(err, windows.ERROR_BAD_UNIT) ||
		errors.Is(err, windows.ERROR_DEV_NOT_EXIST)
}

func classifyWindowsErr(op string, err error) error {
	if err == nil {
		return nil
	}
	if isPlatformDisconnectError(err) {
		return fmt.Errorf("%s: %w: %w", op, ErrDeviceDisconnected, err)
	}
	return fmt.Errorf("%s: %w", op, err)
}

func queryLengthInfo(handle windows.Handle) (uint64, error) {
	var info getLengthInformation
	var returned uint32
	if err := windows.DeviceIoControl(
		handle,
		ioctlDiskGetLengthInfo,
		nil,
		0,
		(*byte)(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
		&returned,
		nil,
	); err != nil {
		return 0, err
	}
	if info.Length <= 0 {
		return 0, fmt.Errorf("non-positive length %d", info.Length)
	}
	return uint64(info.Length), nil
}

func queryLogicalSectorBytes(handle windows.Handle) (uint32, error) {
	query := storagePropertyQuery{
		PropertyID: storageAccessAlignmentProperty,
		QueryType:  storagePropertyStandardQuery,
	}
	var desc storageAccessAlignmentDescriptor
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
	if err == nil && returned >= uint32(unsafe.Sizeof(desc)) && desc.BytesPerLogicalSector > 0 {
		return desc.BytesPerLogicalSector, nil
	}
	if err != nil && isPlatformDisconnectError(err) {
		return 0, err
	}

	var geom diskGeometryEx
	if geomErr := windows.DeviceIoControl(
		handle,
		ioctlDiskGetDriveGeometryEx,
		nil,
		0,
		(*byte)(unsafe.Pointer(&geom)),
		uint32(unsafe.Sizeof(geom)),
		&returned,
		nil,
	); geomErr != nil {
		return 0, geomErr
	}
	return geom.Geometry.BytesPerSector, nil
}

func queryStorageDeviceDescriptor(handle windows.Handle) (model string, serial string, bus discovery.BusType, err error) {
	query := storagePropertyQuery{
		PropertyID: storageDeviceProperty,
		QueryType:  storagePropertyStandardQuery,
	}

	buf := make([]byte, 4096)
	var returned uint32
	if err = windows.DeviceIoControl(
		handle,
		ioctlStorageQueryProperty,
		(*byte)(unsafe.Pointer(&query)),
		uint32(unsafe.Sizeof(query)),
		&buf[0],
		uint32(len(buf)),
		&returned,
		nil,
	); err != nil {
		return "", "", discovery.BusUnknown, err
	}
	headerSize := uint32(unsafe.Sizeof(storageDeviceDescriptorHeader{}))
	if returned < headerSize {
		return "", "", discovery.BusUnknown, fmt.Errorf("short StorageDeviceDescriptor (%d bytes)", returned)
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
			if retryErr == nil {
				retryErr = fmt.Errorf("short StorageDeviceDescriptor (%d bytes)", returned)
			}
			return "", "", discovery.BusUnknown, retryErr
		}
		hdr = (*storageDeviceDescriptorHeader)(unsafe.Pointer(&buf[0]))
	}

	validLen := returned
	if hdr.Size > 0 && hdr.Size < validLen {
		validLen = hdr.Size
	}

	vendor := readCString(buf[:validLen], hdr.VendorIDOffset, headerSize)
	product := readCString(buf[:validLen], hdr.ProductIDOffset, headerSize)
	serial = readCString(buf[:validLen], hdr.SerialNumberOffset, headerSize)
	return combineVendorProduct(vendor, product), serial, mapWindowsBusType(uint16(hdr.BusType)), nil
}

func queryStorageDeviceIDs(handle windows.Handle) []string {
	query := storagePropertyQuery{
		PropertyID: storageDeviceIDProperty,
		QueryType:  storagePropertyStandardQuery,
	}
	buf := make([]byte, 4096)
	var returned uint32
	if err := windows.DeviceIoControl(
		handle,
		ioctlStorageQueryProperty,
		(*byte)(unsafe.Pointer(&query)),
		uint32(unsafe.Sizeof(query)),
		&buf[0],
		uint32(len(buf)),
		&returned,
		nil,
	); err != nil || returned < 12 {
		return nil
	}

	descSize := binary.LittleEndian.Uint32(buf[4:8])
	numIDs := binary.LittleEndian.Uint32(buf[8:12])
	limit := int(returned)
	if descSize > 0 && int(descSize) < limit {
		limit = int(descSize)
	}
	if limit < 12 || numIDs == 0 {
		return nil
	}

	var ids []string
	off := 12
	for i := uint32(0); i < numIDs && off+16 <= limit; i++ {
		codeSet := binary.LittleEndian.Uint32(buf[off : off+4])
		idSize := int(binary.LittleEndian.Uint16(buf[off+8 : off+10]))
		nextOff := int(binary.LittleEndian.Uint16(buf[off+10 : off+12]))
		payloadStart := off + 16
		payloadEnd := payloadStart + idSize
		if idSize > 0 && payloadEnd <= limit {
			raw := buf[payloadStart:payloadEnd]
			if codeSet == 2 || codeSet == 3 {
				if s := strings.TrimSpace(strings.TrimRight(string(raw), "\x00")); s != "" {
					ids = append(ids, s)
				}
			}
			ids = append(ids, strings.ToUpper(hex.EncodeToString(raw)))
		}
		if nextOff <= 0 {
			break
		}
		off += nextOff
	}
	return ids
}

func verifyOpenedHandleIdentity(
	openedModel string,
	openedSerial string,
	openedBus discovery.BusType,
	openedCap uint64,
	openedUniqueIDs []string,
	expected discovery.StableIdentity,
	devicePath string,
) error {
	if openedCap == 0 || openedCap != expected.CapacityBytes {
		return fmt.Errorf("opened device %s capacity %d does not match expected %d", devicePath, openedCap, expected.CapacityBytes)
	}

	trimmedOpenedSerial := strings.TrimSpace(openedSerial)
	expSerial := strings.TrimSpace(expected.Serial)
	expUID := strings.TrimSpace(expected.UniqueID)

	if expSerial != "" {
		if trimmedOpenedSerial == "" {
			return fmt.Errorf("opened device %s did not report expected serial %q", devicePath, expSerial)
		}
		if !strings.EqualFold(trimmedOpenedSerial, expSerial) {
			return fmt.Errorf("opened device %s serial %q does not match expected %q", devicePath, trimmedOpenedSerial, expSerial)
		}
	} else {
		if trimmedOpenedSerial != "" {
			return fmt.Errorf("opened device %s reported unexpected serial %q", devicePath, trimmedOpenedSerial)
		}
		if expUID == "" || !matchesAnyUniqueID(expUID, openedUniqueIDs) {
			return fmt.Errorf("opened device %s did not match expected unique ID %q", devicePath, expUID)
		}
	}

	if oModel := strings.TrimSpace(openedModel); oModel != "" && strings.TrimSpace(expected.Model) != "" {
		lowerOpened := strings.ToLower(oModel)
		lowerExp := strings.ToLower(strings.TrimSpace(expected.Model))
		if lowerOpened != lowerExp && !strings.Contains(lowerOpened, lowerExp) && !strings.Contains(lowerExp, lowerOpened) {
			return fmt.Errorf("opened device %s model %q does not match expected %q", devicePath, oModel, expected.Model)
		}
	}

	if openedBus != "" && openedBus != discovery.BusUnknown && expected.Bus != "" && expected.Bus != discovery.BusUnknown && openedBus != expected.Bus {
		return fmt.Errorf("opened device %s bus %q does not match expected %q", devicePath, openedBus, expected.Bus)
	}
	return nil
}

func matchesAnyUniqueID(expectedUID string, candidateIDs []string) bool {
	normExp := normalizeUniqueIDToken(expectedUID)
	if normExp == "" {
		return false
	}
	for _, id := range candidateIDs {
		normCand := normalizeUniqueIDToken(id)
		if normCand == "" {
			continue
		}
		if normCand == normExp || (len(normCand) >= 16 && strings.Contains(normExp, normCand)) || (len(normExp) >= 16 && strings.Contains(normCand, normExp)) {
			return true
		}
	}
	return false
}

func normalizeUniqueIDToken(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "naa.")
	s = strings.TrimPrefix(s, "eui.")
	replacer := strings.NewReplacer("-", "", ":", "", " ", "")
	return replacer.Replace(s)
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

func mapWindowsBusType(bus uint16) discovery.BusType {
	switch bus {
	case 3, 11:
		return discovery.BusSATA
	case 7:
		return discovery.BusUSB
	case 8:
		return discovery.BusRAID
	case 10:
		return discovery.BusSAS
	case 16:
		return discovery.BusSpaces
	case 17:
		return discovery.BusNVMe
	default:
		return discovery.BusUnknown
	}
}

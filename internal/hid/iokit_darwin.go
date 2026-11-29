//go:build darwin

package hid

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include "iokit_darwin.h"
#include <stdlib.h>
*/
import "C"

import (
	"fmt"
	"sync"
	"time"
	"unsafe"
)

const (
	ioReturnNotPermitted int32 = -536870174 // 0xE00002E2 (kIOReturnNotPermitted)
	ioReturnError        int32 = -536870212 // 0xE00002BC (kIOReturnError)
)

// IOKitTransport implements Transport using macOS IOKit (IOHIDManager/IOHIDDevice).
type IOKitTransport struct{}

// NewIOKitTransport returns a new macOS IOKit HID transport.
func NewIOKitTransport() *IOKitTransport {
	return &IOKitTransport{}
}

// Enumerate lists all HID interfaces matching vendorID (0 matches all vendors).
func (t *IOKitTransport) Enumerate(vendorID uint16) ([]DeviceInfo, error) {
	var cDevices *C.gokvm_device_info_t
	var cCount C.int

	rc := C.gokvm_hid_enumerate(C.uint16_t(vendorID), &cDevices, &cCount)
	if rc != 0 {
		return nil, fmt.Errorf("hid: IOKit enumeration failed (rc=%d)", int(rc))
	}
	if cCount == 0 || cDevices == nil {
		return nil, nil
	}
	defer C.free(unsafe.Pointer(cDevices))

	slice := unsafe.Slice(cDevices, int(cCount))
	out := make([]DeviceInfo, 0, int(cCount))
	for _, cd := range slice {
		info := DeviceInfo{
			VendorID:               uint16(cd.vendor_id),
			ProductID:              uint16(cd.product_id),
			Product:                C.GoString(&cd.product[0]),
			Transport:              C.GoString(&cd.transport[0]),
			SerialNumber:           C.GoString(&cd.serial_number[0]),
			PhysicalDeviceUniqueID: C.GoString(&cd.physical_unique_id[0]),
			LocationID:             uint64(cd.location_id),
			PrimaryUsagePage:       uint16(cd.primary_usage_page),
			PrimaryUsage:           uint16(cd.primary_usage),
			MaxInputReportSize:     int(cd.max_input_report_size),
			MaxOutputReportSize:    int(cd.max_output_report_size),
			MaxFeatureReportSize:   int(cd.max_feature_report_size),
		}
		if cd.usage_pair_count > 0 {
			info.UsagePairs = make([]UsagePair, int(cd.usage_pair_count))
			for i := 0; i < int(cd.usage_pair_count); i++ {
				info.UsagePairs[i] = UsagePair{
					UsagePage: uint16(cd.usage_pairs[i].usage_page),
					Usage:     uint16(cd.usage_pairs[i].usage),
				}
			}
		}
		out = append(out, info)
	}
	return out, nil
}

// Open opens a specific HID interface in non-exclusive mode.
func (t *IOKitTransport) Open(info DeviceInfo) (Device, error) {
	var cSerial *C.char
	if info.SerialNumber != "" {
		cSerial = C.CString(info.SerialNumber)
		defer C.free(unsafe.Pointer(cSerial))
	}
	var cUnique *C.char
	if info.PhysicalDeviceUniqueID != "" {
		cUnique = C.CString(info.PhysicalDeviceUniqueID)
		defer C.free(unsafe.Pointer(cUnique))
	}

	var dev *C.gokvm_hid_device_t
	rc := int32(C.gokvm_hid_open(
		C.uint16_t(info.VendorID),
		C.uint16_t(info.ProductID),
		C.uint64_t(info.LocationID),
		cSerial,
		cUnique,
		&dev,
	))
	if rc != 0 {
		if rc == -1 {
			return nil, ErrDeviceNotFound
		}
		if rc == ioReturnNotPermitted {
			return nil, &OpenError{IOReturn: rc, Err: ErrNotPermitted}
		}
		return nil, &OpenError{IOReturn: rc, Err: fmt.Errorf("hid: IOHIDDeviceOpen failed")}
	}

	return &ioKitDevice{dev: dev}, nil
}

type ioKitDevice struct {
	mu  sync.Mutex
	dev *C.gokvm_hid_device_t
}

func (d *ioKitDevice) WriteReport(report []byte) error {
	if len(report) == 0 {
		return fmt.Errorf("hid: empty report")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.dev == nil {
		return ErrDeviceClosed
	}

	rc := int32(C.gokvm_hid_write(d.dev, (*C.uint8_t)(unsafe.Pointer(&report[0])), C.size_t(len(report))))
	if rc == 0 {
		return nil
	}
	if rc == -2 {
		return ErrDeviceRemoved
	}
	if rc == ioReturnNotPermitted {
		return &OpenError{IOReturn: rc, Err: ErrNotPermitted}
	}
	if rc == ioReturnError {
		return fmt.Errorf("%w: IOHIDDeviceSetReport failed (IOReturn=0x%08x)", ErrTransient, uint32(rc))
	}
	return fmt.Errorf("hid: IOHIDDeviceSetReport failed (IOReturn=0x%08x)", uint32(rc))
}

func (d *ioKitDevice) ReadReport(timeout time.Duration) ([]byte, error) {
	d.mu.Lock()
	dev := d.dev
	d.mu.Unlock()
	if dev == nil {
		return nil, ErrDeviceClosed
	}

	ms := int(timeout / time.Millisecond)
	if ms < 1 {
		ms = 1
	}

	var buf [C.GOKVM_MAX_REPORT_LEN]byte
	n := int(C.gokvm_hid_read(dev, (*C.uint8_t)(unsafe.Pointer(&buf[0])), C.size_t(len(buf)), C.int(ms)))
	switch {
	case n > 0:
		out := make([]byte, n)
		copy(out, buf[:n])
		return out, nil
	case n == 0:
		return nil, ErrTimeout
	case n == -2:
		return nil, ErrDeviceRemoved
	case n == -3:
		return nil, ErrDeviceClosed
	default:
		return nil, fmt.Errorf("hid: read failed (rc=%d)", n)
	}
}

func (d *ioKitDevice) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.dev == nil {
		return nil
	}
	C.gokvm_hid_close(d.dev)
	d.dev = nil
	return nil
}

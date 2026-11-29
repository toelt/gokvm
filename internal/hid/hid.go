// Package hid abstracts macOS HID transport (IOKit) for enumerating and
// communicating with Logitech control endpoints.
package hid

import (
	"errors"
	"fmt"
	"time"
)

// LogitechVendorID is Logitech's USB/Bluetooth vendor identifier.
const LogitechVendorID uint16 = 0x046D

// HID++ vendor-defined usage page and usage observed on Logitech BLE/receiver control interfaces.
const (
	UsagePageHIDPP uint16 = 0xFF43
	UsageHIDPPLong uint16 = 0x0202
)

var (
	ErrDeviceNotFound = errors.New("hid: device not found")
	ErrDeviceRemoved  = errors.New("hid: device removed")
	ErrDeviceClosed   = errors.New("hid: device closed")
	ErrTimeout        = errors.New("hid: read timeout")
	ErrNotPermitted   = errors.New("hid: access denied (check macOS Input Monitoring permission)")
	ErrTransient      = errors.New("hid: transient IOKit error")
)

// UsagePair represents a HID usage page and usage from DeviceUsagePairs.
type UsagePair struct {
	UsagePage uint16 `json:"usage_page"`
	Usage     uint16 `json:"usage"`
}

// DeviceInfo describes an enumerated HID interface.
type DeviceInfo struct {
	VendorID               uint16      `json:"vendor_id"`
	ProductID              uint16      `json:"product_id"`
	Product                string      `json:"product"`
	Transport              string      `json:"transport"`
	SerialNumber           string      `json:"serial_number,omitempty"`
	PhysicalDeviceUniqueID string      `json:"physical_device_unique_id,omitempty"`
	LocationID             uint64      `json:"location_id"`
	PrimaryUsagePage       uint16      `json:"primary_usage_page"`
	PrimaryUsage           uint16      `json:"primary_usage"`
	UsagePairs             []UsagePair `json:"usage_pairs,omitempty"`
	MaxInputReportSize     int         `json:"max_input_report_size"`
	MaxOutputReportSize    int         `json:"max_output_report_size"`
	MaxFeatureReportSize   int         `json:"max_feature_report_size"`
}

// SupportsHIDPP reports whether the device advertises the Logitech HID++ vendor usage page (0xFF43).
func (d DeviceInfo) SupportsHIDPP() bool {
	if d.PrimaryUsagePage == UsagePageHIDPP {
		return true
	}
	for _, pair := range d.UsagePairs {
		if pair.UsagePage == UsagePageHIDPP {
			return true
		}
	}
	return false
}

// StableID returns the strongest available stable identity string for this device.
func (d DeviceInfo) StableID() string {
	if d.SerialNumber != "" {
		return d.SerialNumber
	}
	if d.PhysicalDeviceUniqueID != "" {
		return d.PhysicalDeviceUniqueID
	}
	return fmt.Sprintf("vid:%04x:pid:%04x:loc:%x", d.VendorID, d.ProductID, d.LocationID)
}

// OpenError preserves the underlying macOS IOReturn code when opening a HID interface fails.
type OpenError struct {
	IOReturn int32
	Err      error
}

func (e *OpenError) Error() string {
	return fmt.Sprintf("%v (IOReturn=0x%08x)", e.Err, uint32(e.IOReturn))
}

func (e *OpenError) Unwrap() error {
	return e.Err
}

// Device represents an open HID endpoint capable of sending and receiving reports.
type Device interface {
	WriteReport(report []byte) error
	ReadReport(timeout time.Duration) ([]byte, error)
	Close() error
}

// Transport enumerates and opens HID interfaces.
type Transport interface {
	Enumerate(vendorID uint16) ([]DeviceInfo, error)
	Open(info DeviceInfo) (Device, error)
}

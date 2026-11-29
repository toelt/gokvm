// Package hidpp implements the Logitech HID++ 2.0 protocol (IRoot feature
// resolution and ChangeHost queries).
package hidpp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gokvm/internal/hid"
)

const (
	ShortReportID byte = 0x10
	LongReportID  byte = 0x11

	ShortReportLen = 7
	LongReportLen  = 20

	// DeviceIndexBLE is the HID++ device index used by direct Bluetooth Low Energy devices.
	DeviceIndexBLE byte = 0xFF

	FeatureIndexRoot  byte   = 0x00
	FeatureRoot       uint16 = 0x0000
	FeatureChangeHost uint16 = 0x1814

	// IRoot (0x0000) function numbers.
	funcRootGetFeature byte = 0x00
	funcRootPing       byte = 0x01

	// ChangeHost (0x1814) function numbers.
	funcChangeHostGetHostInfo    byte = 0x00
	funcChangeHostSetCurrentHost byte = 0x01

	// HID++ 2.0 error report feature index.
	errorFeatureIndex byte = 0xFF
)

// ErrFeatureUnsupported indicates the device does not expose a requested HID++ feature.
var ErrFeatureUnsupported = errors.New("hidpp: feature not supported")

// ProtocolError represents a HID++ 2.0 error response from the device.
type ProtocolError struct {
	FeatureIndex byte
	Function     byte
	SoftwareID   byte
	Code         byte
}

func (e *ProtocolError) Error() string {
	return fmt.Sprintf("hidpp: protocol error 0x%02x (%s) for feature=0x%02x func=0x%x swid=0x%x",
		e.Code, errorCodeName(e.Code), e.FeatureIndex, e.Function, e.SoftwareID)
}

func errorCodeName(code byte) string {
	switch code {
	case 0x01:
		return "unknown"
	case 0x02:
		return "invalid argument"
	case 0x03:
		return "out of range"
	case 0x04:
		return "hardware error"
	case 0x05:
		return "logitech internal"
	case 0x06:
		return "invalid feature index"
	case 0x07:
		return "invalid function id"
	case 0x08:
		return "busy"
	case 0x09:
		return "unsupported"
	default:
		return "unspecified"
	}
}

// ProtocolVersion is returned by IRoot ping/getProtocolVersion.
type ProtocolVersion struct {
	Major byte `json:"major"`
	Minor byte `json:"minor"`
}

func (v ProtocolVersion) String() string {
	return fmt.Sprintf("%d.%d", v.Major, v.Minor)
}

// FeatureInfo describes a dynamically resolved HID++ 2.0 feature.
type FeatureInfo struct {
	ID      uint16 `json:"id"`
	Index   byte   `json:"index"`
	Type    byte   `json:"type"`
	Version byte   `json:"version"`
}

// HostInfo is returned by ChangeHost (0x1814) getHostInfo (function 0x00).
// Per Logitech HID++ 2.0 ChangeHost specification:
//
//	byte 0 (reply[4]): numHosts (total Easy-Switch slots, e.g. 3)
//	byte 1 (reply[5]): currentHost (0-based active slot, 0..numHosts-1)
//	byte 2 (reply[6]): flags (enhanced host switch / capability bits)
type HostInfo struct {
	NumHosts        byte `json:"num_hosts"`
	CurrentHost     byte `json:"current_host"`    // 0-based slot (0..2)
	CurrentChannel  int  `json:"current_channel"` // 1-based Easy-Switch channel (1..3)
	CapabilityFlags byte `json:"capability_flags"`
}

// Client performs serialized HID++ 2.0 requests over an open hid.Device.
type Client struct {
	dev          hid.Device
	deviceIndex  byte
	swID         byte
	queryTimeout time.Duration
	maxAttempts  int
}

// NewClient creates a HID++ 2.0 client for the given open device and device index.
func NewClient(dev hid.Device, deviceIndex byte) *Client {
	return &Client{
		dev:          dev,
		deviceIndex:  deviceIndex,
		swID:         0x0A,
		queryTimeout: 600 * time.Millisecond,
		maxAttempts:  3,
	}
}

func (c *Client) nextSwID() byte {
	c.swID++
	if c.swID == 0 || c.swID > 0x0F {
		c.swID = 1
	}
	return c.swID
}

// Ping queries IRoot function 0x01 to verify HID++ 2.0 reachability and protocol version.
func (c *Client) Ping(ctx context.Context) (ProtocolVersion, error) {
	const pingData byte = 0xAA
	reply, err := c.requestWithRetry(ctx, FeatureIndexRoot, funcRootPing, []byte{0x00, 0x00, pingData})
	if err != nil {
		return ProtocolVersion{}, err
	}
	if len(reply) < 7 {
		return ProtocolVersion{}, fmt.Errorf("hidpp: short ping reply (%d bytes)", len(reply))
	}
	return ProtocolVersion{
		Major: reply[4],
		Minor: reply[5],
	}, nil
}

// GetFeatureIndex resolves a 16-bit HID++ 2.0 feature ID to its runtime feature index via IRoot.
func (c *Client) GetFeatureIndex(ctx context.Context, featureID uint16) (FeatureInfo, error) {
	params := []byte{byte(featureID >> 8), byte(featureID & 0xFF)}
	reply, err := c.requestWithRetry(ctx, FeatureIndexRoot, funcRootGetFeature, params)
	if err != nil {
		return FeatureInfo{}, err
	}
	if len(reply) < 7 {
		return FeatureInfo{}, fmt.Errorf("hidpp: short getFeature reply (%d bytes)", len(reply))
	}
	if reply[4] == 0 {
		return FeatureInfo{}, fmt.Errorf("%w: 0x%04x", ErrFeatureUnsupported, featureID)
	}
	return FeatureInfo{
		ID:      featureID,
		Index:   reply[4],
		Type:    reply[5],
		Version: reply[6],
	}, nil
}

// GetHostInfo queries ChangeHost (0x1814) function 0x00 to read host count and active slot.
func (c *Client) GetHostInfo(ctx context.Context, changeHostIndex byte) (HostInfo, error) {
	if changeHostIndex == 0 {
		return HostInfo{}, fmt.Errorf("hidpp: invalid ChangeHost feature index 0")
	}
	reply, err := c.requestWithRetry(ctx, changeHostIndex, funcChangeHostGetHostInfo, nil)
	if err != nil {
		return HostInfo{}, err
	}
	if len(reply) < 7 {
		return HostInfo{}, fmt.Errorf("hidpp: short getHostInfo reply (%d bytes)", len(reply))
	}
	return HostInfo{
		NumHosts:        reply[4],
		CurrentHost:     reply[5],
		CurrentChannel:  int(reply[5]) + 1,
		CapabilityFlags: reply[6],
	}, nil
}

// SetHostOutcome describes what the local transport observed after a SetCurrentHost write.
type SetHostOutcome string

const (
	SetHostAcknowledged SetHostOutcome = "acknowledged"
	SetHostDisconnected SetHostOutcome = "disconnected"
	SetHostTimeout      SetHostOutcome = "timeout"
)

// SetHostResult records local evidence from a single SetCurrentHost submission.
type SetHostResult struct {
	TargetSlot    byte           `json:"target_slot"`
	TargetChannel int            `json:"target_channel"`
	Outcome       SetHostOutcome `json:"outcome"`
	Detail        string         `json:"detail,omitempty"`
}

// SetCurrentHost requests a switch to a 0-based Easy-Switch host slot (0..2).
// Unlike read-only queries, it sends the write exactly once and never retries,
// then waits for a bounded window to observe an acknowledgment, protocol error,
// or device disconnect.
func (c *Client) SetCurrentHost(ctx context.Context, changeHostIndex byte, slot byte) (SetHostResult, error) {
	if changeHostIndex == 0 {
		return SetHostResult{}, fmt.Errorf("hidpp: invalid ChangeHost feature index 0")
	}
	res := SetHostResult{
		TargetSlot:    slot,
		TargetChannel: int(slot) + 1,
	}

	swID := c.nextSwID()
	funcSwID := ((funcChangeHostSetCurrentHost & 0x0F) << 4) | (swID & 0x0F)

	var req [LongReportLen]byte
	req[0] = LongReportID
	req[1] = c.deviceIndex
	req[2] = changeHostIndex
	req[3] = funcSwID
	req[4] = slot

	if err := c.dev.WriteReport(req[:]); err != nil {
		return res, fmt.Errorf("hidpp: write setCurrentHost failed: %w", err)
	}

	// Observation window: device may ACK immediately or drop BLE link mid-handoff.
	obsWindow := 1000 * time.Millisecond
	deadline := time.Now().Add(obsWindow)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}

	for {
		if err := ctx.Err(); err != nil {
			res.Outcome = SetHostTimeout
			res.Detail = err.Error()
			return res, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			res.Outcome = SetHostTimeout
			res.Detail = "no reply within observation window after write"
			return res, nil
		}

		report, err := c.dev.ReadReport(remaining)
		if err != nil {
			if errors.Is(err, hid.ErrDeviceRemoved) {
				res.Outcome = SetHostDisconnected
				res.Detail = "control endpoint removed after write"
				return res, nil
			}
			if errors.Is(err, hid.ErrTimeout) {
				res.Outcome = SetHostTimeout
				res.Detail = "no reply within observation window after write"
				return res, nil
			}
			return res, fmt.Errorf("hidpp: post-write read error: %w", err)
		}
		if len(report) < ShortReportLen {
			continue
		}
		if report[0] != LongReportID && report[0] != ShortReportID {
			continue
		}
		if report[1] != c.deviceIndex {
			continue
		}
		if report[2] == errorFeatureIndex && report[3] == changeHostIndex && report[4] == funcSwID {
			return res, &ProtocolError{
				FeatureIndex: changeHostIndex,
				Function:     funcChangeHostSetCurrentHost,
				SoftwareID:   swID,
				Code:         report[5],
			}
		}
		if report[2] == changeHostIndex && report[3] == funcSwID {
			res.Outcome = SetHostAcknowledged
			res.Detail = "device acknowledged setCurrentHost"
			return res, nil
		}
	}
}

func (c *Client) requestWithRetry(ctx context.Context, featureIndex, fn byte, params []byte) ([]byte, error) {
	attempts := c.maxAttempts
	if attempts < 1 {
		attempts = 1
	}

	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		reply, err := c.requestOnce(ctx, featureIndex, fn, params)
		if err == nil {
			return reply, nil
		}
		lastErr = err
		if !errors.Is(err, hid.ErrTimeout) && !errors.Is(err, hid.ErrTransient) {
			return nil, err
		}
		if attempt < attempts {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	return nil, lastErr
}

func (c *Client) requestOnce(ctx context.Context, featureIndex, fn byte, params []byte) ([]byte, error) {
	swID := c.nextSwID()
	funcSwID := ((fn & 0x0F) << 4) | (swID & 0x0F)

	var req [LongReportLen]byte
	req[0] = LongReportID
	req[1] = c.deviceIndex
	req[2] = featureIndex
	req[3] = funcSwID
	copy(req[4:], params)

	if err := c.dev.WriteReport(req[:]); err != nil {
		return nil, fmt.Errorf("hidpp: write failed: %w", err)
	}

	deadline := time.Now().Add(c.queryTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, hid.ErrTimeout
		}

		report, err := c.dev.ReadReport(remaining)
		if err != nil {
			return nil, err
		}
		if len(report) < ShortReportLen {
			continue
		}
		if report[0] != LongReportID && report[0] != ShortReportID {
			continue
		}
		if report[1] != c.deviceIndex {
			continue
		}

		// HID++ 2.0 error reply: [reportID, devIdx, 0xFF, origFeatureIdx, origFuncSwID, errCode, ...]
		if report[2] == errorFeatureIndex && report[3] == featureIndex && report[4] == funcSwID {
			return nil, &ProtocolError{
				FeatureIndex: featureIndex,
				Function:     fn,
				SoftwareID:   swID,
				Code:         report[5],
			}
		}

		if report[2] == featureIndex && report[3] == funcSwID {
			return report, nil
		}
		// Ignore unrelated notifications / replies.
	}
}

// Package peripheral provides a generic peripheral abstraction for mouse and keyboard roles.
package peripheral

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"gokvm/internal/hid"
	"gokvm/internal/hidpp"
)

// Role identifies whether a peripheral is the configured mouse or keyboard.
type Role string

const (
	RoleMouse    Role = "mouse"
	RoleKeyboard Role = "keyboard"
)

var (
	ErrNotFound  = errors.New("peripheral: matching device not found")
	ErrAmbiguous = errors.New("peripheral: selector matched multiple HID++ devices")
)

// ProbeState holds read-only preflight inspection results for a single peripheral.
type ProbeState struct {
	Role            Role                  `json:"role"`
	Selector        string                `json:"selector"`
	Device          hid.DeviceInfo        `json:"device"`
	ProtocolVersion hidpp.ProtocolVersion `json:"protocol_version"`
	ChangeHost      hidpp.FeatureInfo     `json:"change_host"`
	HostInfo        hidpp.HostInfo        `json:"host_info"`
}

// Session represents an open, preflighted peripheral ready for a host-change command.
type Session struct {
	State  ProbeState
	dev    hid.Device
	client *hidpp.Client
}

// Close releases the underlying HID handle.
func (s *Session) Close() error {
	if s.dev != nil {
		return s.dev.Close()
	}
	return nil
}

// SwitchChannel validates the target channel against NumHosts and sends SetCurrentHost once.
func (s *Session) SwitchChannel(ctx context.Context, channel int) (hidpp.SetHostResult, error) {
	if channel < 1 || channel > int(s.State.HostInfo.NumHosts) {
		return hidpp.SetHostResult{}, fmt.Errorf("peripheral %s: channel %d out of range 1..%d",
			s.State.Role, channel, s.State.HostInfo.NumHosts)
	}
	slot := byte(channel - 1)
	return s.client.SetCurrentHost(ctx, s.State.ChangeHost.Index, slot)
}

// Manager discovers, validates, and opens Logitech HID++ peripherals.
type Manager struct {
	Transport hid.Transport
}

// NewManager creates a peripheral Manager using the provided HID transport.
func NewManager(t hid.Transport) *Manager {
	return &Manager{Transport: t}
}

// ResolveAndPreflight enumerates Logitech HID++ devices, matches selector unambiguously,
// opens the control endpoint, pings HID++ 2.0, resolves ChangeHost (0x1814), and queries HostInfo.
func (m *Manager) ResolveAndPreflight(ctx context.Context, role Role, selector string, targetChannel int) (*Session, error) {
	devices, err := m.Transport.Enumerate(hid.LogitechVendorID)
	if err != nil {
		return nil, fmt.Errorf("peripheral %s: enumerate failed: %w", role, err)
	}

	matches := matchHIDPPDevices(devices, selector)
	if len(matches) == 0 {
		return nil, fmt.Errorf("peripheral %s (%q): %w", role, selector, ErrNotFound)
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("peripheral %s (%q): %w (%d matches)", role, selector, ErrAmbiguous, len(matches))
	}
	info := matches[0]

	dev, err := m.Transport.Open(info)
	if err != nil {
		return nil, fmt.Errorf("peripheral %s (%s): open failed: %w", role, info.Product, err)
	}

	client := hidpp.NewClient(dev, hidpp.DeviceIndexBLE)

	ver, err := client.Ping(ctx)
	if err != nil {
		_ = dev.Close()
		return nil, fmt.Errorf("peripheral %s (%s): HID++ ping failed: %w", role, info.Product, err)
	}

	feat, err := client.GetFeatureIndex(ctx, hidpp.FeatureChangeHost)
	if err != nil {
		_ = dev.Close()
		return nil, fmt.Errorf("peripheral %s (%s): resolve ChangeHost failed: %w", role, info.Product, err)
	}

	hostInfo, err := client.GetHostInfo(ctx, feat.Index)
	if err != nil {
		_ = dev.Close()
		return nil, fmt.Errorf("peripheral %s (%s): getHostInfo failed: %w", role, info.Product, err)
	}

	if targetChannel > 0 && (targetChannel < 1 || targetChannel > int(hostInfo.NumHosts)) {
		_ = dev.Close()
		return nil, fmt.Errorf("peripheral %s (%s): target channel %d outside device range 1..%d",
			role, info.Product, targetChannel, hostInfo.NumHosts)
	}

	return &Session{
		State: ProbeState{
			Role:            role,
			Selector:        selector,
			Device:          info,
			ProtocolVersion: ver,
			ChangeHost:      feat,
			HostInfo:        hostInfo,
		},
		dev:    dev,
		client: client,
	}, nil
}

func matchHIDPPDevices(devices []hid.DeviceInfo, selector string) []hid.DeviceInfo {
	sel := strings.TrimSpace(selector)
	var out []hid.DeviceInfo
	for _, d := range devices {
		if !d.SupportsHIDPP() {
			continue
		}
		if d.SerialNumber == sel || d.PhysicalDeviceUniqueID == sel || d.StableID() == sel {
			out = append(out, d)
		}
	}
	return out
}

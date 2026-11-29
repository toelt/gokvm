// Package config loads and validates GoKVM YAML configuration files.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const SupportedVersion = 1

var ErrInvalidConfig = errors.New("invalid configuration")

// Config mirrors the configuration model from PLAN.md Section 9.10.
type Config struct {
	Version   int                 `yaml:"version"`
	LocalHost string              `yaml:"local_host"`
	Display   DisplayConfig       `yaml:"display"`
	Devices   DevicesConfig       `yaml:"devices"`
	Hosts     map[string]HostSpec `yaml:"hosts"`
	Switching SwitchingConfig     `yaml:"switching"`
	Hotkey    HotkeyConfig        `yaml:"hotkey"`
}

type DisplayConfig struct {
	Backend    string  `yaml:"backend"`
	Executable string  `yaml:"executable"`
	Selector   *string `yaml:"selector"`
}

type DevicesConfig struct {
	Mouse    DeviceSelector `yaml:"mouse"`
	Keyboard DeviceSelector `yaml:"keyboard"`
}

type DeviceSelector struct {
	Selector *string `yaml:"selector"`
}

type HostSpec struct {
	DisplayInput *int         `yaml:"display_input"`
	Channels     HostChannels `yaml:"channels"`
}

type HostChannels struct {
	Mouse    *int `yaml:"mouse"`
	Keyboard *int `yaml:"keyboard"`
}

type SwitchingConfig struct {
	Order             []string `yaml:"order"`
	RequireAllDevices *bool    `yaml:"require_all_devices"`
}

type HotkeyConfig struct {
	Enabled  bool    `yaml:"enabled"`
	Shortcut *string `yaml:"shortcut"`
}

// DefaultConfigPath returns ~/Library/Application Support/GoKVM/config.yaml.
func DefaultConfigPath() (string, error) {
	dir, err := SupportDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.yaml"), nil
}

// DefaultStatePath returns ~/Library/Application Support/GoKVM/state.json.
func DefaultStatePath() (string, error) {
	dir, err := SupportDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "state.json"), nil
}

// DefaultLockPath returns a per-user runtime lock path in os.TempDir() ($TMPDIR).
func DefaultLockPath() (string, error) {
	return filepath.Join(os.TempDir(), "gokvm.lock"), nil
}

// DefaultDaemonLockPath returns the single-instance lock path for `gokvm daemon`.
func DefaultDaemonLockPath() (string, error) {
	return filepath.Join(os.TempDir(), "gokvm-daemon.lock"), nil
}

// DefaultSocketPath returns the per-user Unix-domain socket path for `gokvm daemon`.
func DefaultSocketPath() (string, error) {
	return filepath.Join(os.TempDir(), "gokvm.sock"), nil
}

// SupportDir returns ~/Library/Application Support/GoKVM.
func SupportDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, "Library", "Application Support", "GoKVM"), nil
}

// Load reads and strictly validates a YAML configuration file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	return Parse(data)
}

// Parse unmarshals and validates YAML config bytes, rejecting unknown keys.
func Parse(data []byte) (*Config, error) {
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	// Ensure there isn't a second trailing YAML document.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("%w: unexpected extra YAML document", ErrInvalidConfig)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Validate enforces all Section 9.10 invariants.
func (c *Config) Validate() error {
	if c.Version != SupportedVersion {
		return fmt.Errorf("%w: unsupported version %d (want %d)", ErrInvalidConfig, c.Version, SupportedVersion)
	}

	c.LocalHost = strings.TrimSpace(c.LocalHost)
	if c.LocalHost == "" {
		return fmt.Errorf("%w: local_host is required", ErrInvalidConfig)
	}

	if c.Display.Backend != "" && c.Display.Backend != "m1ddc" {
		return fmt.Errorf("%w: unsupported display.backend %q", ErrInvalidConfig, c.Display.Backend)
	}
	if strings.TrimSpace(c.Display.Executable) == "" {
		return fmt.Errorf("%w: display.executable is required", ErrInvalidConfig)
	}
	if !filepath.IsAbs(c.Display.Executable) {
		return fmt.Errorf("%w: display.executable must be an absolute path (%q)", ErrInvalidConfig, c.Display.Executable)
	}
	if c.Display.Selector == nil || strings.TrimSpace(*c.Display.Selector) == "" {
		return fmt.Errorf("%w: display.selector is required", ErrInvalidConfig)
	}

	if c.Devices.Mouse.Selector == nil || strings.TrimSpace(*c.Devices.Mouse.Selector) == "" {
		return fmt.Errorf("%w: devices.mouse.selector is required", ErrInvalidConfig)
	}
	if c.Devices.Keyboard.Selector == nil || strings.TrimSpace(*c.Devices.Keyboard.Selector) == "" {
		return fmt.Errorf("%w: devices.keyboard.selector is required", ErrInvalidConfig)
	}
	if strings.TrimSpace(*c.Devices.Mouse.Selector) == strings.TrimSpace(*c.Devices.Keyboard.Selector) {
		return fmt.Errorf("%w: devices.mouse.selector and devices.keyboard.selector must be distinct", ErrInvalidConfig)
	}

	if len(c.Hosts) < 2 {
		return fmt.Errorf("%w: at least 2 hosts must be configured", ErrInvalidConfig)
	}
	if _, ok := c.Hosts[c.LocalHost]; !ok {
		return fmt.Errorf("%w: local_host %q not found in hosts", ErrInvalidConfig, c.LocalHost)
	}

	mouseSlots := make(map[int]string, len(c.Hosts))
	keyboardSlots := make(map[int]string, len(c.Hosts))

	for name, spec := range c.Hosts {
		if strings.TrimSpace(name) == "" || strings.ContainsAny(name, " \t\n") {
			return fmt.Errorf("%w: invalid host name %q", ErrInvalidConfig, name)
		}
		if spec.DisplayInput == nil || *spec.DisplayInput <= 0 {
			return fmt.Errorf("%w: hosts.%s.display_input must be a positive integer", ErrInvalidConfig, name)
		}
		if spec.Channels.Mouse == nil || *spec.Channels.Mouse < 1 || *spec.Channels.Mouse > 3 {
			return fmt.Errorf("%w: hosts.%s.channels.mouse must be 1..3", ErrInvalidConfig, name)
		}
		if spec.Channels.Keyboard == nil || *spec.Channels.Keyboard < 1 || *spec.Channels.Keyboard > 3 {
			return fmt.Errorf("%w: hosts.%s.channels.keyboard must be 1..3", ErrInvalidConfig, name)
		}
		if prev, dup := mouseSlots[*spec.Channels.Mouse]; dup {
			return fmt.Errorf("%w: hosts %q and %q share mouse channel %d", ErrInvalidConfig, prev, name, *spec.Channels.Mouse)
		}
		mouseSlots[*spec.Channels.Mouse] = name

		if prev, dup := keyboardSlots[*spec.Channels.Keyboard]; dup {
			return fmt.Errorf("%w: hosts %q and %q share keyboard channel %d", ErrInvalidConfig, prev, name, *spec.Channels.Keyboard)
		}
		keyboardSlots[*spec.Channels.Keyboard] = name
	}

	expectedOrder := []string{"display", "mouse", "keyboard"}
	if len(c.Switching.Order) == 0 {
		c.Switching.Order = expectedOrder
	} else if !slices.Equal(c.Switching.Order, expectedOrder) {
		return fmt.Errorf("%w: switching.order must be [display, mouse, keyboard] in v1 (got %v)", ErrInvalidConfig, c.Switching.Order)
	}

	if c.Switching.RequireAllDevices == nil {
		t := true
		c.Switching.RequireAllDevices = &t
	}

	if c.Hotkey.Enabled && (c.Hotkey.Shortcut == nil || strings.TrimSpace(*c.Hotkey.Shortcut) == "") {
		return fmt.Errorf("%w: hotkey.shortcut is required when hotkey.enabled is true", ErrInvalidConfig)
	}

	return nil
}

// OtherHost returns the destination host name for two-host setups.
func (c *Config) OtherHost() (string, error) {
	if len(c.Hosts) != 2 {
		return "", fmt.Errorf("toggle requires exactly 2 configured hosts (found %d); specify target host explicitly", len(c.Hosts))
	}
	for name := range c.Hosts {
		if name != c.LocalHost {
			return name, nil
		}
	}
	return "", fmt.Errorf("no remote host found besides %q", c.LocalHost)
}

package config

import (
	"errors"
	"strings"
	"testing"
)

const validYAML = `
version: 1
local_host: macmini

display:
  backend: m1ddc
  executable: /opt/homebrew/bin/m1ddc
  selector: "93224440-F36A-4FA7-B24B-84CA3174FBAE"

devices:
  mouse:
    selector: "F7B70B9AC5E36C9B"
  keyboard:
    selector: "60BE98955D1721CD"

hosts:
  macbook:
    display_input: 17
    channels:
      mouse: 2
      keyboard: 2
  macmini:
    display_input: 18
    channels:
      mouse: 1
      keyboard: 1

switching:
  order: [display, mouse, keyboard]
  require_all_devices: true

hotkey:
  enabled: false
  shortcut: null
`

func TestParseValidConfig(t *testing.T) {
	cfg, err := Parse([]byte(validYAML))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if cfg.LocalHost != "macmini" {
		t.Fatalf("LocalHost = %q, want macmini", cfg.LocalHost)
	}
	other, err := cfg.OtherHost()
	if err != nil || other != "macbook" {
		t.Fatalf("OtherHost() = (%q, %v), want (macbook, nil)", other, err)
	}
}

func TestParseRejectsUnknownField(t *testing.T) {
	bad := validYAML + "\nextra_field: 123\n"
	_, err := Parse([]byte(bad))
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig, got %v", err)
	}
}

func TestParseRejectsSharedChannel(t *testing.T) {
	bad := strings.Replace(validYAML, "mouse: 2", "mouse: 1", 1)
	_, err := Parse([]byte(bad))
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig, got %v", err)
	}
}

func TestParseRejectsNullSelector(t *testing.T) {
	bad := strings.Replace(validYAML, `"F7B70B9AC5E36C9B"`, "null", 1)
	_, err := Parse([]byte(bad))
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig, got %v", err)
	}
}

func TestParseRejectsOutOfRangeChannel(t *testing.T) {
	bad := strings.Replace(validYAML, "keyboard: 2", "keyboard: 4", 1)
	_, err := Parse([]byte(bad))
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig, got %v", err)
	}
}

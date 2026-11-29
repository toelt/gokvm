// Package hotkey integrates native macOS global shortcut registration and key-release handling.
package hotkey

import (
	"fmt"
	"strings"
)

// Spec represents a parsed global shortcut (Carbon virtual keycode + Carbon modifier mask).
type Spec struct {
	Raw       string
	KeyCode   uint32
	Modifiers uint32
}

// Carbon modifier flags (from <Carbon/Carbon.h> Events.h).
const (
	modCmd     uint32 = 1 << 8  // cmdKey
	modShift   uint32 = 1 << 9  // shiftKey
	modOption  uint32 = 1 << 11 // optionKey
	modControl uint32 = 1 << 12 // controlKey
)

// macOS virtual keycodes (from <Carbon/Carbon.h> HIToolbox/Events.h).
var keyCodeMap = map[string]uint32{
	"a": 0x00, "s": 0x01, "d": 0x02, "f": 0x03, "h": 0x04, "g": 0x05, "z": 0x06, "x": 0x07,
	"c": 0x08, "v": 0x09, "b": 0x0B, "q": 0x0C, "w": 0x0D, "e": 0x0E, "r": 0x0F, "y": 0x10,
	"t": 0x11, "1": 0x12, "2": 0x13, "3": 0x14, "4": 0x15, "6": 0x16, "5": 0x17, "=": 0x18,
	"9": 0x19, "7": 0x1A, "-": 0x1B, "8": 0x1C, "0": 0x1D, "]": 0x1E, "o": 0x1F, "u": 0x20,
	"[": 0x21, "i": 0x22, "p": 0x23, "return": 0x24, "enter": 0x24, "l": 0x25, "j": 0x26,
	"'": 0x27, "k": 0x28, ";": 0x29, "\\": 0x2A, ",": 0x2B, "/": 0x2C, "n": 0x2D, "m": 0x2E,
	".": 0x2F, "tab": 0x30, "space": 0x31, "`": 0x32, "delete": 0x33, "escape": 0x35, "esc": 0x35,

	"f1": 0x7A, "f2": 0x78, "f3": 0x63, "f4": 0x76, "f5": 0x60, "f6": 0x61,
	"f7": 0x62, "f8": 0x64, "f9": 0x65, "f10": 0x6D, "f11": 0x67, "f12": 0x6F,
	"f13": 0x69, "printscreen": 0x69, "prtsc": 0x69,
	"f14": 0x6B, "f15": 0x71, "f16": 0x6A, "f17": 0x40, "f18": 0x4F, "f19": 0x50, "f20": 0x5A,
}

// ParseShortcut parses strings like "f13", "printscreen", or "ctrl+opt+cmd+k".
func ParseShortcut(raw string) (Spec, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Spec{}, fmt.Errorf("hotkey: empty shortcut")
	}
	parts := strings.Split(s, "+")
	var mods uint32
	var key string

	for _, p := range parts {
		tok := strings.ToLower(strings.TrimSpace(p))
		if tok == "" {
			return Spec{}, fmt.Errorf("hotkey: invalid shortcut %q", raw)
		}
		switch tok {
		case "cmd", "command", "super":
			mods |= modCmd
		case "ctrl", "control":
			mods |= modControl
		case "opt", "option", "alt":
			mods |= modOption
		case "shift":
			mods |= modShift
		default:
			if key != "" {
				return Spec{}, fmt.Errorf("hotkey: multiple keys (%q and %q) in %q", key, tok, raw)
			}
			key = tok
		}
	}

	if key == "" {
		return Spec{}, fmt.Errorf("hotkey: missing key in %q", raw)
	}
	code, ok := keyCodeMap[key]
	if !ok {
		return Spec{}, fmt.Errorf("hotkey: unknown key %q in %q", key, raw)
	}

	return Spec{
		Raw:       s,
		KeyCode:   code,
		Modifiers: mods,
	}, nil
}

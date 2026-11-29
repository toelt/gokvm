package hotkey

import "testing"

func TestParseShortcut(t *testing.T) {
	cases := []struct {
		in      string
		wantKey uint32
		wantMod uint32
	}{
		{"f13", 0x69, 0},
		{"printscreen", 0x69, 0},
		{"ctrl+opt+cmd+k", 0x28, modControl | modOption | modCmd},
		{"Command+Shift+Space", 0x31, modCmd | modShift},
	}

	for _, tc := range cases {
		got, err := ParseShortcut(tc.in)
		if err != nil {
			t.Fatalf("ParseShortcut(%q) error = %v", tc.in, err)
		}
		if got.KeyCode != tc.wantKey || got.Modifiers != tc.wantMod {
			t.Fatalf("ParseShortcut(%q) = (0x%x, 0x%x), want (0x%x, 0x%x)",
				tc.in, got.KeyCode, got.Modifiers, tc.wantKey, tc.wantMod)
		}
	}
}

func TestParseShortcutInvalid(t *testing.T) {
	for _, bad := range []string{"", "ctrl+", "ctrl+a+b", "ctrl+unknownkey"} {
		if _, err := ParseShortcut(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

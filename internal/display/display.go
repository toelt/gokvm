// Package display controls external monitor input selection via DDC/CI (initially m1ddc).
package display

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// DefaultM1DDCPath is the default Homebrew path for m1ddc on Apple Silicon.
const DefaultM1DDCPath = "/opt/homebrew/bin/m1ddc"

// Info describes a discovered external display from m1ddc.
type Info struct {
	Index           int    `json:"index"`
	ProductName     string `json:"product_name"`
	Manufacturer    string `json:"manufacturer,omitempty"`
	AlphanumericSN  string `json:"an_serial,omitempty"`
	DisplayID       string `json:"display_id,omitempty"`
	SystemUUID      string `json:"system_uuid,omitempty"`
	EDIDUUID        string `json:"edid_uuid,omitempty"`
	IOLocation      string `json:"io_location,omitempty"`
	CurrentInputRaw *int   `json:"current_input_raw,omitempty"`
	CurrentInput    *int   `json:"current_input,omitempty"`
	InputReadError  string `json:"input_read_error,omitempty"`
}

// Controller abstracts monitor discovery and DDC/CI input switching.
type Controller interface {
	List(ctx context.Context) ([]Info, error)
	GetInput(ctx context.Context, selector string) (raw int, vcp int, err error)
	SetInput(ctx context.Context, selector string, input int) error
}

// Adapter invokes m1ddc directly without a shell and with bounded timeouts.
type Adapter struct {
	Executable string
	Timeout    time.Duration
}

// NewAdapter creates an m1ddc display adapter.
func NewAdapter(executable string) *Adapter {
	if executable == "" {
		executable = DefaultM1DDCPath
	}
	return &Adapter{
		Executable: executable,
		Timeout:    5 * time.Second,
	}
}

// List enumerates connected external displays via `m1ddc display list detailed`.
func (a *Adapter) List(ctx context.Context) ([]Info, error) {
	out, err := a.run(ctx, "display", "list", "detailed")
	if err != nil {
		return nil, err
	}
	return ParseDetailedList(out), nil
}

// GetInput reads the current monitor input via `m1ddc display <selector> get input`.
// Returns both the raw integer returned by m1ddc and the low-byte VCP input code
// (e.g., Dell monitors return 4626 = 0x1212 where low byte 0x12 = 18 is HDMI 2).
func (a *Adapter) GetInput(ctx context.Context, selector string) (raw int, vcp int, err error) {
	out, err := a.run(ctx, "display", selector, "get", "input")
	if err != nil {
		return 0, 0, err
	}
	raw, err = strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, 0, fmt.Errorf("display: unexpected get input output %q: %w", strings.TrimSpace(out), err)
	}
	return raw, raw & 0xFF, nil
}

// SetInput requests a DDC/CI input change via `m1ddc display <selector> set input <input>`.
func (a *Adapter) SetInput(ctx context.Context, selector string, input int) error {
	if selector == "" {
		return fmt.Errorf("display: empty selector")
	}
	_, err := a.run(ctx, "display", selector, "set", "input", strconv.Itoa(input))
	return err
}

func (a *Adapter) run(ctx context.Context, args ...string) (string, error) {
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, a.Executable, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg != "" {
			return "", fmt.Errorf("display: m1ddc %s failed: %s (%w)", strings.Join(args, " "), msg, err)
		}
		return "", fmt.Errorf("display: m1ddc %s failed: %w", strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}

// ParseDetailedList parses the stdout of `m1ddc display list detailed`.
func ParseDetailedList(output string) []Info {
	var displays []Info
	var cur *Info

	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if closeIdx := strings.Index(line, "]"); closeIdx > 1 {
				idx, err := strconv.Atoi(line[1:closeIdx])
				if err == nil {
					displays = append(displays, Info{Index: idx})
					cur = &displays[len(displays)-1]
					rest := strings.TrimSpace(line[closeIdx+1:])
					if openParen := strings.LastIndex(rest, "("); openParen > 0 && strings.HasSuffix(rest, ")") {
						cur.ProductName = strings.TrimSpace(rest[:openParen])
						cur.SystemUUID = strings.TrimSpace(rest[openParen+1 : len(rest)-1])
					} else {
						cur.ProductName = rest
					}
					continue
				}
			}
		}

		if cur == nil || !strings.HasPrefix(line, "-") {
			continue
		}
		kv := strings.TrimSpace(strings.TrimPrefix(line, "-"))
		colon := strings.Index(kv, ":")
		if colon < 0 {
			continue
		}
		key := strings.TrimSpace(kv[:colon])
		val := strings.TrimSpace(kv[colon+1:])

		switch key {
		case "Product name":
			cur.ProductName = val
		case "Manufacturer":
			cur.Manufacturer = val
		case "AN Serial":
			cur.AlphanumericSN = val
		case "Display ID":
			cur.DisplayID = val
		case "System UUID":
			cur.SystemUUID = val
		case "EDID UUID":
			cur.EDIDUUID = val
		case "IO Location":
			cur.IOLocation = val
		}
	}

	return displays
}

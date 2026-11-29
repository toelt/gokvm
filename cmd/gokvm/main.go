package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"gokvm/internal/config"
	"gokvm/internal/display"
	"gokvm/internal/hid"
	"gokvm/internal/hidpp"
	"gokvm/internal/hotkey"
	"gokvm/internal/orchestrator"
	"gokvm/internal/peripheral"
	"gokvm/internal/service"
)

const (
	exitOK        = 0
	exitFailed    = 1
	exitInvalid   = 2
	exitPreflight = 3
	exitBusy      = 4
	exitPartial   = 5
	exitUncertain = 6
)

type peripheralProbe struct {
	Device          hid.DeviceInfo         `json:"device"`
	SupportsHIDPP   bool                   `json:"supports_hidpp"`
	StableID        string                 `json:"stable_id"`
	ProtocolVersion *hidpp.ProtocolVersion `json:"protocol_version,omitempty"`
	ChangeHost      *hidpp.FeatureInfo     `json:"change_host,omitempty"`
	HostInfo        *hidpp.HostInfo        `json:"host_info,omitempty"`
	ProbeError      string                 `json:"probe_error,omitempty"`
}

type discoverReport struct {
	Displays     []display.Info    `json:"displays"`
	DisplayError string            `json:"display_error,omitempty"`
	Peripherals  []peripheralProbe `json:"peripherals"`
	HIDError     string            `json:"hid_error,omitempty"`
}

type statusReport struct {
	LocalHost     string                        `json:"local_host"`
	Displays      []display.Info                `json:"displays,omitempty"`
	DisplayError  string                        `json:"display_error,omitempty"`
	Mouse         *peripheral.ProbeState        `json:"mouse,omitempty"`
	MouseError    string                        `json:"mouse_error,omitempty"`
	Keyboard      *peripheral.ProbeState        `json:"keyboard,omitempty"`
	KeyboardError string                        `json:"keyboard_error,omitempty"`
	LastOperation *orchestrator.OperationRecord `json:"last_operation,omitempty"`
	StateError    string                        `json:"state_error,omitempty"`
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(exitInvalid)
	}

	switch os.Args[1] {
	case "discover":
		os.Exit(runDiscover(os.Args[2:]))
	case "status":
		os.Exit(runStatus(os.Args[2:]))
	case "switch":
		os.Exit(runSwitch(os.Args[2:]))
	case "toggle":
		os.Exit(runToggle(os.Args[2:]))
	case "daemon":
		os.Exit(runDaemon(os.Args[2:]))
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", os.Args[1])
		usage()
		os.Exit(exitInvalid)
	}
}

func defaultConfigFlag() string {
	p, err := config.DefaultConfigPath()
	if err != nil {
		return ""
	}
	return p
}

func loadConfigAndOrch(cfgPath string, verbose bool) (*config.Config, *orchestrator.Orchestrator, int) {
	if cfgPath == "" {
		fmt.Fprintln(os.Stderr, "error: config path could not be determined")
		return nil, nil, exitInvalid
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		return nil, nil, exitInvalid
	}
	statePath, err := config.DefaultStatePath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "state path error: %v\n", err)
		return nil, nil, exitFailed
	}
	lockPath, err := config.DefaultLockPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "lock path error: %v\n", err)
		return nil, nil, exitFailed
	}
	var logger *slog.Logger
	if verbose {
		logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}
	return cfg, orchestrator.New(cfg, statePath, lockPath, logger), exitOK
}

func runSwitch(args []string) int {
	fs := flag.NewFlagSet("switch", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigFlag(), "path to config.yaml")
	onlyFlag := fs.String("only", "", "comma-separated subset of components: display,mouse,keyboard")
	dryRun := fs.Bool("dry-run", false, "run preflight checks without performing hardware writes")
	asJSON := fs.Bool("json", false, "output structured JSON")
	verbose := fs.Bool("v", false, "log structured events to stderr")
	if err := parseFlagsAnyOrder(fs, args, map[string]bool{"config": true, "only": true}); err != nil {
		return exitInvalid
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: gokvm switch [flags] <target-host>")
		return exitInvalid
	}
	targetHost := fs.Arg(0)

	only, err := orchestrator.ParseComponents(*onlyFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid --only value: %v\n", err)
		return exitInvalid
	}

	_, orch, code := loadConfigAndOrch(*cfgPath, *verbose)
	if code != exitOK {
		return code
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if resp, handled, code := tryDaemonRequest(ctx, service.Request{
		Action:     "switch",
		TargetHost: targetHost,
		Only:       only,
		DryRun:     *dryRun,
	}); handled {
		if code != exitOK {
			return code
		}
		return reportServiceResponse(resp, *asJSON)
	}

	rec, err := orch.Switch(ctx, orchestrator.SwitchOptions{
		TargetHost: targetHost,
		Only:       only,
		DryRun:     *dryRun,
	})
	return reportOperationResult(rec, err, *asJSON)
}

// parseFlagsAnyOrder reorders flags before positional arguments so users can write
// either `gokvm switch --only mouse macbook` or `gokvm switch macbook --only mouse`.
func parseFlagsAnyOrder(fs *flag.FlagSet, args []string, takesValue map[string]bool) error {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if len(a) > 1 && a[0] == '-' {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if !strings.Contains(name, "=") && takesValue[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		} else {
			pos = append(pos, a)
		}
	}
	return fs.Parse(append(flags, pos...))
}

func runToggle(args []string) int {
	fs := flag.NewFlagSet("toggle", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigFlag(), "path to config.yaml")
	dryRun := fs.Bool("dry-run", false, "run preflight checks without performing hardware writes")
	asJSON := fs.Bool("json", false, "output structured JSON")
	verbose := fs.Bool("v", false, "log structured events to stderr")
	if err := fs.Parse(args); err != nil {
		return exitInvalid
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: gokvm toggle [flags]")
		return exitInvalid
	}

	_, orch, code := loadConfigAndOrch(*cfgPath, *verbose)
	if code != exitOK {
		return code
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if resp, handled, code := tryDaemonRequest(ctx, service.Request{
		Action: "toggle",
		DryRun: *dryRun,
	}); handled {
		if code != exitOK {
			return code
		}
		return reportServiceResponse(resp, *asJSON)
	}

	rec, err := orch.Toggle(ctx, *dryRun)
	return reportOperationResult(rec, err, *asJSON)
}

func runStatus(args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigFlag(), "path to config.yaml")
	asJSON := fs.Bool("json", false, "output structured JSON")
	if err := fs.Parse(args); err != nil {
		return exitInvalid
	}

	cfg, orch, code := loadConfigAndOrch(*cfgPath, false)
	if code != exitOK {
		return code
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	rep := statusReport{LocalHost: cfg.LocalHost}

	dispAdapter := display.NewAdapter(cfg.Display.Executable)
	displays, err := dispAdapter.List(ctx)
	if err != nil {
		rep.DisplayError = err.Error()
	} else {
		for i := range displays {
			sel := displays[i].SystemUUID
			if sel == "" {
				sel = displays[i].DisplayID
			}
			if sel != "" {
				if raw, vcp, readErr := dispAdapter.GetInput(ctx, sel); readErr == nil {
					displays[i].CurrentInputRaw = &raw
					displays[i].CurrentInput = &vcp
				} else {
					displays[i].InputReadError = readErr.Error()
				}
			}
		}
		rep.Displays = displays
	}

	mgr := peripheral.NewManager(hid.NewIOKitTransport())
	if sess, err := mgr.ResolveAndPreflight(ctx, peripheral.RoleMouse, *cfg.Devices.Mouse.Selector, 0); err != nil {
		rep.MouseError = err.Error()
	} else {
		st := sess.State
		rep.Mouse = &st
		_ = sess.Close()
	}
	if sess, err := mgr.ResolveAndPreflight(ctx, peripheral.RoleKeyboard, *cfg.Devices.Keyboard.Selector, 0); err != nil {
		rep.KeyboardError = err.Error()
	} else {
		st := sess.State
		rep.Keyboard = &st
		_ = sess.Close()
	}

	if last, err := orch.LoadState(); err != nil {
		rep.StateError = err.Error()
	} else {
		rep.LastOperation = last
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return exitOK
	}

	fmt.Printf("Local host: %s\n", rep.LocalHost)
	fmt.Println("\nObserved Display:")
	if rep.DisplayError != "" {
		fmt.Printf("  error: %s\n", rep.DisplayError)
	} else if len(rep.Displays) == 0 {
		fmt.Println("  (none)")
	} else {
		for _, d := range rep.Displays {
			in := "unknown"
			if d.CurrentInput != nil {
				in = fmt.Sprintf("%d", *d.CurrentInput)
			}
			fmt.Printf("  %s (%s): input=%s\n", d.ProductName, d.SystemUUID, in)
		}
	}

	fmt.Println("\nObserved Peripherals:")
	if rep.MouseError != "" {
		fmt.Printf("  mouse:    unavailable (%s)\n", rep.MouseError)
	} else if rep.Mouse != nil {
		fmt.Printf("  mouse:    %s channel=%d/%d\n", rep.Mouse.Device.Product, rep.Mouse.HostInfo.CurrentChannel, rep.Mouse.HostInfo.NumHosts)
	}
	if rep.KeyboardError != "" {
		fmt.Printf("  keyboard: unavailable (%s)\n", rep.KeyboardError)
	} else if rep.Keyboard != nil {
		fmt.Printf("  keyboard: %s channel=%d/%d\n", rep.Keyboard.Device.Product, rep.Keyboard.HostInfo.CurrentChannel, rep.Keyboard.HostInfo.NumHosts)
	}

	fmt.Println("\nLast Operation:")
	if rep.StateError != "" {
		fmt.Printf("  error: %s\n", rep.StateError)
	} else if rep.LastOperation == nil {
		fmt.Println("  (none recorded)")
	} else {
		printOperationText(rep.LastOperation)
	}
	return exitOK
}

func reportOperationResult(rec *orchestrator.OperationRecord, err error, asJSON bool) int {
	if asJSON && rec != nil {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rec)
	} else if rec != nil {
		printOperationText(rec)
	} else if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
	}

	if err == nil {
		return exitOK
	}
	if !asJSON && rec != nil && rec.Error != "" {
		fmt.Fprintf(os.Stderr, "error: %s\n", rec.Error)
	}

	switch {
	case errors.Is(err, orchestrator.ErrInvalidTarget), errors.Is(err, orchestrator.ErrMixedState):
		return exitInvalid
	case errors.Is(err, orchestrator.ErrPreflight):
		return exitPreflight
	case errors.Is(err, orchestrator.ErrBusy):
		return exitBusy
	case rec != nil && rec.Overall == orchestrator.OverallUncertain:
		return exitUncertain
	case rec != nil && rec.Overall == orchestrator.OverallPartial:
		return exitPartial
	default:
		return exitFailed
	}
}

func tryDaemonRequest(ctx context.Context, req service.Request) (*service.Response, bool, int) {
	daemonLock, err := config.DefaultDaemonLockPath()
	if err != nil {
		return nil, false, exitOK
	}
	running, err := service.IsDaemonRunning(daemonLock)
	if err != nil || !running {
		return nil, false, exitOK
	}
	sockPath, err := config.DefaultSocketPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "daemon socket path error: %v\n", err)
		return nil, true, exitFailed
	}
	resp, err := service.Send(ctx, sockPath, req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return nil, true, exitFailed
	}
	return resp, true, exitOK
}

func reportServiceResponse(resp *service.Response, asJSON bool) int {
	if asJSON && resp.Record != nil {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(resp.Record)
	} else if resp.Record != nil {
		printOperationText(resp.Record)
	}
	if resp.Error == "" {
		return exitOK
	}
	if !asJSON {
		fmt.Fprintf(os.Stderr, "error: %s\n", resp.Error)
	}
	switch resp.Code {
	case "invalid":
		return exitInvalid
	case "preflight":
		return exitPreflight
	case "busy":
		return exitBusy
	case "uncertain":
		return exitUncertain
	case "partial":
		return exitPartial
	default:
		return exitFailed
	}
}

func runDaemon(args []string) int {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigFlag(), "path to config.yaml")
	if err := fs.Parse(args); err != nil {
		return exitInvalid
	}

	cfg, orch, code := loadConfigAndOrch(*cfgPath, true)
	if code != exitOK {
		return code
	}

	sockPath, err := config.DefaultSocketPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "socket path error: %v\n", err)
		return exitFailed
	}
	daemonLock, err := config.DefaultDaemonLockPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "daemon lock path error: %v\n", err)
		return exitFailed
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if cfg.Hotkey.Enabled {
		spec, err := hotkey.ParseShortcut(*cfg.Hotkey.Shortcut)
		if err != nil {
			fmt.Fprintf(os.Stderr, "hotkey config error: %v\n", err)
			return exitInvalid
		}
		logger.Info("hotkey_registering", "shortcut", spec.Raw, "keycode", fmt.Sprintf("0x%x", spec.KeyCode), "modifiers", fmt.Sprintf("0x%x", spec.Modifiers))
		go func() {
			err := hotkey.Run(ctx, spec, func() {
				reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				logger.Info("hotkey_triggered", "shortcut", spec.Raw)
				if _, err := orch.Toggle(reqCtx, false); err != nil {
					logger.Error("hotkey_toggle_failed", "err", err)
				}
			})
			if err != nil && ctx.Err() == nil {
				logger.Error("hotkey_error", "err", err)
				stop()
			}
		}()
	} else {
		logger.Info("hotkey_disabled")
	}

	srv := &service.Server{
		SocketPath: sockPath,
		LockPath:   daemonLock,
		Handler:    orch,
		Logger:     logger,
	}
	if err := srv.Run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "daemon error: %v\n", err)
		return exitFailed
	}
	return exitOK
}

func printOperationText(rec *orchestrator.OperationRecord) {
	mode := ""
	if rec.DryRun {
		mode = " (dry-run)"
	}
	if rec.InProgress {
		mode += " [INTERRUPTED]"
	}
	fmt.Printf("Operation %s%s: %s -> %s [%s]\n", rec.OperationID, mode, rec.LocalHost, rec.TargetHost, rec.Overall)
	for _, comp := range []orchestrator.Component{orchestrator.ComponentDisplay, orchestrator.ComponentMouse, orchestrator.ComponentKeyboard} {
		c, ok := rec.Components[comp]
		if !ok || !c.Selected {
			continue
		}
		line := fmt.Sprintf("  %-8s %-14s target=%d", comp, c.Status, c.TargetValue)
		if c.ObservedBefore != "" {
			line += fmt.Sprintf(" before=%q", c.ObservedBefore)
		}
		if c.Evidence != "" {
			line += fmt.Sprintf(" evidence=%q", c.Evidence)
		}
		if c.Error != "" {
			line += fmt.Sprintf(" err=%q", c.Error)
		}
		fmt.Println(line)
	}
}

func runDiscover(args []string) int {
	fs := flag.NewFlagSet("discover", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "output structured JSON")
	configSnippet := fs.Bool("config-snippet", false, "emit copy-pasteable YAML selector snippet")
	m1ddcPath := fs.String("m1ddc", display.DefaultM1DDCPath, "path to m1ddc executable")
	_ = fs.Parse(args)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var report discoverReport

	dispAdapter := display.NewAdapter(*m1ddcPath)
	displays, err := dispAdapter.List(ctx)
	if err != nil {
		report.DisplayError = err.Error()
	} else {
		for i := range displays {
			selector := displays[i].SystemUUID
			if selector == "" {
				selector = displays[i].DisplayID
			}
			if selector != "" {
				raw, vcp, readErr := dispAdapter.GetInput(ctx, selector)
				if readErr != nil {
					displays[i].InputReadError = readErr.Error()
				} else {
					displays[i].CurrentInputRaw = &raw
					displays[i].CurrentInput = &vcp
				}
			}
		}
		report.Displays = displays
	}

	transport := hid.NewIOKitTransport()
	devices, err := transport.Enumerate(hid.LogitechVendorID)
	if err != nil {
		report.HIDError = err.Error()
	} else {
		for _, devInfo := range devices {
			probe := peripheralProbe{
				Device:        devInfo,
				SupportsHIDPP: devInfo.SupportsHIDPP(),
				StableID:      devInfo.StableID(),
			}
			if probe.SupportsHIDPP {
				probeHIDPP(ctx, transport, devInfo, &probe)
			}
			report.Peripherals = append(report.Peripherals, probe)
		}
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
		return exitOK
	}

	if *configSnippet {
		printConfigSnippet(report, *m1ddcPath)
		return exitOK
	}

	printDiscoverText(report)
	return exitOK
}

func probeHIDPP(ctx context.Context, transport hid.Transport, info hid.DeviceInfo, out *peripheralProbe) {
	dev, err := transport.Open(info)
	if err != nil {
		out.ProbeError = err.Error()
		return
	}
	defer dev.Close()

	client := hidpp.NewClient(dev, hidpp.DeviceIndexBLE)

	ver, err := client.Ping(ctx)
	if err != nil {
		out.ProbeError = fmt.Sprintf("ping: %v", err)
		return
	}
	out.ProtocolVersion = &ver

	feat, err := client.GetFeatureIndex(ctx, hidpp.FeatureChangeHost)
	if err != nil {
		out.ProbeError = fmt.Sprintf("getFeature(0x1814): %v", err)
		return
	}
	out.ChangeHost = &feat

	hostInfo, err := client.GetHostInfo(ctx, feat.Index)
	if err != nil {
		out.ProbeError = fmt.Sprintf("getHostInfo: %v", err)
		return
	}
	out.HostInfo = &hostInfo
}

func printDiscoverText(r discoverReport) {
	fmt.Println("Displays:")
	if r.DisplayError != "" {
		fmt.Printf("  error: %s\n", r.DisplayError)
	} else if len(r.Displays) == 0 {
		fmt.Println("  (none found)")
	} else {
		for _, d := range r.Displays {
			fmt.Printf("  [%d] %s\n", d.Index, d.ProductName)
			fmt.Printf("      System UUID: %s\n", d.SystemUUID)
			fmt.Printf("      EDID UUID:   %s\n", d.EDIDUUID)
			if d.AlphanumericSN != "" {
				fmt.Printf("      Serial:      %s\n", d.AlphanumericSN)
			}
			if d.CurrentInput != nil && d.CurrentInputRaw != nil {
				fmt.Printf("      Input:       %d (raw=%d, 0x%04x)\n", *d.CurrentInput, *d.CurrentInputRaw, *d.CurrentInputRaw)
			} else if d.InputReadError != "" {
				fmt.Printf("      Input:       error: %s\n", d.InputReadError)
			}
		}
	}

	fmt.Println("\nLogitech HID Peripherals:")
	if r.HIDError != "" {
		fmt.Printf("  error: %s\n", r.HIDError)
	} else if len(r.Peripherals) == 0 {
		fmt.Println("  (none found)")
	} else {
		for i, p := range r.Peripherals {
			d := p.Device
			fmt.Printf("  [%d] %s (VID=0x%04x PID=0x%04x)\n", i+1, d.Product, d.VendorID, d.ProductID)
			fmt.Printf("      Transport:   %s\n", d.Transport)
			fmt.Printf("      Stable ID:   %s\n", p.StableID)
			if d.SerialNumber != "" {
				fmt.Printf("      Serial:      %s\n", d.SerialNumber)
			}
			if d.PhysicalDeviceUniqueID != "" {
				fmt.Printf("      Unique ID:   %s\n", d.PhysicalDeviceUniqueID)
			}
			fmt.Printf("      Reports:     in=%d out=%d feature=%d\n", d.MaxInputReportSize, d.MaxOutputReportSize, d.MaxFeatureReportSize)
			fmt.Printf("      HID++ 0xFF43:%v\n", p.SupportsHIDPP)
			if p.ProtocolVersion != nil {
				fmt.Printf("      Protocol:    HID++ %s\n", p.ProtocolVersion)
			}
			if p.ChangeHost != nil {
				fmt.Printf("      ChangeHost:  index=0x%02x (version=%d)\n", p.ChangeHost.Index, p.ChangeHost.Version)
			}
			if p.HostInfo != nil {
				fmt.Printf("      Host Info:   channel %d of %d (slot=%d, caps=0x%02x)\n",
					p.HostInfo.CurrentChannel, p.HostInfo.NumHosts, p.HostInfo.CurrentHost, p.HostInfo.CapabilityFlags)
			}
			if p.ProbeError != "" {
				fmt.Printf("      Probe Error: %s\n", p.ProbeError)
			}
		}
	}
}

func printConfigSnippet(r discoverReport, m1ddcPath string) {
	fmt.Println("# Discovered selectors for this Mac (paste into config.yaml):")
	fmt.Println("display:")
	fmt.Println("  backend: m1ddc")
	fmt.Printf("  executable: %s\n", m1ddcPath)
	if len(r.Displays) > 0 && r.Displays[0].SystemUUID != "" {
		fmt.Printf("  selector: %q  # %s\n", r.Displays[0].SystemUUID, r.Displays[0].ProductName)
	} else {
		fmt.Println("  selector: null")
	}

	fmt.Println("\ndevices:")
	var mouseSel, kbSel string
	for _, p := range r.Peripherals {
		if !p.SupportsHIDPP {
			continue
		}
		name := strings.ToLower(p.Device.Product)
		if strings.Contains(name, "mouse") || strings.Contains(name, "mx master") || strings.Contains(name, "anywhere") {
			if mouseSel == "" {
				mouseSel = p.StableID
			}
		} else if strings.Contains(name, "k860") || strings.Contains(name, "keyboard") || strings.Contains(name, "keys") {
			if kbSel == "" {
				kbSel = p.StableID
			}
		}
	}
	if mouseSel != "" {
		fmt.Printf("  mouse:\n    selector: %q\n", mouseSel)
	} else {
		fmt.Println("  mouse:\n    selector: null")
	}
	if kbSel != "" {
		fmt.Printf("  keyboard:\n    selector: %q\n", kbSel)
	} else {
		fmt.Println("  keyboard:\n    selector: null")
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `Usage: gokvm <command> [flags]

Commands:
  discover   Enumerate and query local displays and Logitech HID interfaces
  status     Show local observations and last switch outcome
  switch     Switch required components to a named target host
  toggle     Switch away from the configured local host (two-host setups)
  daemon     Run the local user service in the foreground`)
}

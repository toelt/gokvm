// Package orchestrator coordinates preflight checks, sequential switching,
// locking, structured logging, and atomic outcome persistence.
package orchestrator

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"gokvm/internal/config"
	"gokvm/internal/display"
	"gokvm/internal/hid"
	"gokvm/internal/hidpp"
	"gokvm/internal/peripheral"
)

var (
	ErrBusy          = errors.New("another gokvm switch operation is in progress")
	ErrPreflight     = errors.New("preflight check failed")
	ErrInvalidTarget = errors.New("invalid switch target")
	ErrMixedState    = errors.New("local peripheral state contradicts configuration; specify an explicit target host")
)

// Component identifies one of the three controlled devices.
type Component string

const (
	ComponentDisplay  Component = "display"
	ComponentMouse    Component = "mouse"
	ComponentKeyboard Component = "keyboard"
)

// ComponentStatus tracks per-device evidence without inventing destination confirmation.
type ComponentStatus string

const (
	StatusNotAttempted ComponentStatus = "not_attempted"
	StatusSubmitted    ComponentStatus = "submitted"
	StatusAcknowledged ComponentStatus = "acknowledged"
	StatusFailed       ComponentStatus = "failed"
	StatusUncertain    ComponentStatus = "uncertain"
)

// OverallStatus summarizes the operation outcome.
type OverallStatus string

const (
	OverallDryRun              OverallStatus = "dry_run"
	OverallCompletedSubmission OverallStatus = "completed_submission"
	OverallPartial             OverallStatus = "partial"
	OverallFailed              OverallStatus = "failed"
	OverallUncertain           OverallStatus = "uncertain"
)

// ComponentResult captures the planned action and observed evidence for one component.
type ComponentResult struct {
	Selected       bool            `json:"selected"`
	Status         ComponentStatus `json:"status"`
	TargetValue    int             `json:"target_value,omitempty"`
	ObservedBefore string          `json:"observed_before,omitempty"`
	Evidence       string          `json:"evidence,omitempty"`
	Error          string          `json:"error,omitempty"`
	DurationMs     int64           `json:"duration_ms,omitempty"`
}

// OperationRecord is persisted atomically to state.json.
type OperationRecord struct {
	OperationID string                        `json:"operation_id"`
	StartedAt   time.Time                     `json:"started_at"`
	FinishedAt  *time.Time                    `json:"finished_at,omitempty"`
	LocalHost   string                        `json:"local_host"`
	TargetHost  string                        `json:"target_host"`
	DryRun      bool                          `json:"dry_run"`
	Only        []Component                   `json:"only"`
	Overall     OverallStatus                 `json:"overall"`
	InProgress  bool                          `json:"in_progress"`
	Components  map[Component]ComponentResult `json:"components"`
	Error       string                        `json:"error,omitempty"`
}

// SwitchOptions configures a Switch invocation.
type SwitchOptions struct {
	TargetHost string
	Only       []Component
	DryRun     bool
}

// PeripheralResolver abstracts peripheral preflight/opening for testing.
type PeripheralResolver interface {
	ResolveAndPreflight(ctx context.Context, role peripheral.Role, selector string, targetChannel int) (PeripheralSession, error)
}

// PeripheralSession abstracts an open, preflighted peripheral.
type PeripheralSession interface {
	ProbeState() peripheral.ProbeState
	SwitchChannel(ctx context.Context, channel int) (hidpp.SetHostResult, error)
	Close() error
}

type realPeripheralResolver struct {
	mgr *peripheral.Manager
}

func (r *realPeripheralResolver) ResolveAndPreflight(ctx context.Context, role peripheral.Role, selector string, targetChannel int) (PeripheralSession, error) {
	sess, err := r.mgr.ResolveAndPreflight(ctx, role, selector, targetChannel)
	if err != nil {
		return nil, err
	}
	return &realPeripheralSession{sess: sess}, nil
}

type realPeripheralSession struct {
	sess *peripheral.Session
}

func (s *realPeripheralSession) ProbeState() peripheral.ProbeState { return s.sess.State }
func (s *realPeripheralSession) SwitchChannel(ctx context.Context, channel int) (hidpp.SetHostResult, error) {
	return s.sess.SwitchChannel(ctx, channel)
}
func (s *realPeripheralSession) Close() error { return s.sess.Close() }

// Orchestrator owns locking, preflight, sequential switching, and state persistence.
type Orchestrator struct {
	Cfg         *config.Config
	Display     display.Controller
	Peripherals PeripheralResolver
	StatePath   string
	LockPath    string
	Logger      *slog.Logger
}

// New constructs a production Orchestrator wired to m1ddc and IOKit HID++.
func New(cfg *config.Config, statePath, lockPath string, logger *slog.Logger) *Orchestrator {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Orchestrator{
		Cfg:         cfg,
		Display:     display.NewAdapter(cfg.Display.Executable),
		Peripherals: &realPeripheralResolver{mgr: peripheral.NewManager(hid.NewIOKitTransport())},
		StatePath:   statePath,
		LockPath:    lockPath,
		Logger:      logger,
	}
}

// ParseComponents parses a comma-separated component list (e.g. "mouse" or "display,mouse").
func ParseComponents(raw string) ([]Component, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	seen := make(map[Component]bool)
	var out []Component
	for _, part := range strings.Split(raw, ",") {
		c := Component(strings.ToLower(strings.TrimSpace(part)))
		switch c {
		case ComponentDisplay, ComponentMouse, ComponentKeyboard:
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		default:
			return nil, fmt.Errorf("unknown component %q (expected display, mouse, or keyboard)", part)
		}
	}
	return out, nil
}

// Switch performs preflight and sequential switching to opts.TargetHost.
func (o *Orchestrator) Switch(ctx context.Context, opts SwitchOptions) (*OperationRecord, error) {
	selected, err := o.resolveSelection(opts.Only)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidTarget, err)
	}

	hostSpec, ok := o.Cfg.Hosts[opts.TargetHost]
	if !ok {
		return nil, fmt.Errorf("%w: unknown host %q", ErrInvalidTarget, opts.TargetHost)
	}

	if opts.TargetHost == o.Cfg.LocalHost {
		if slices.Contains(selected, ComponentMouse) || slices.Contains(selected, ComponentKeyboard) {
			return nil, fmt.Errorf("%w: target %q is local_host; peripheral handoff to self is rejected (use --only display to pull monitor input back)",
				ErrInvalidTarget, opts.TargetHost)
		}
	}

	unlock, err := o.acquireLock()
	if err != nil {
		return nil, err
	}
	defer unlock()

	opID := newOperationID()
	rec := &OperationRecord{
		OperationID: opID,
		StartedAt:   time.Now().UTC(),
		LocalHost:   o.Cfg.LocalHost,
		TargetHost:  opts.TargetHost,
		DryRun:      opts.DryRun,
		Only:        selected,
		Overall:     OverallFailed,
		InProgress:  !opts.DryRun,
		Components: map[Component]ComponentResult{
			ComponentDisplay:  {Selected: slices.Contains(selected, ComponentDisplay), Status: StatusNotAttempted, TargetValue: *hostSpec.DisplayInput},
			ComponentMouse:    {Selected: slices.Contains(selected, ComponentMouse), Status: StatusNotAttempted, TargetValue: *hostSpec.Channels.Mouse},
			ComponentKeyboard: {Selected: slices.Contains(selected, ComponentKeyboard), Status: StatusNotAttempted, TargetValue: *hostSpec.Channels.Keyboard},
		},
	}

	o.Logger.Info("switch_start", "op_id", opID, "target", opts.TargetHost, "only", selected, "dry_run", opts.DryRun)

	// Preflight all selected components before any writes.
	var mouseSess, kbSess PeripheralSession
	defer func() {
		if mouseSess != nil {
			_ = mouseSess.Close()
		}
		if kbSess != nil {
			_ = kbSess.Close()
		}
	}()

	var resolvedDisplaySelector string
	if rec.Components[ComponentDisplay].Selected {
		sel, err := o.preflightDisplay(ctx, rec)
		if err != nil {
			o.finalize(rec, OverallFailed, err)
			return rec, fmt.Errorf("%w: %v", ErrPreflight, err)
		}
		resolvedDisplaySelector = sel
	}
	if rec.Components[ComponentMouse].Selected {
		sess, err := o.preflightPeripheral(ctx, rec, ComponentMouse, peripheral.RoleMouse, *o.Cfg.Devices.Mouse.Selector, *hostSpec.Channels.Mouse)
		if err != nil {
			o.finalize(rec, OverallFailed, err)
			return rec, fmt.Errorf("%w: %v", ErrPreflight, err)
		}
		mouseSess = sess
	}
	if rec.Components[ComponentKeyboard].Selected {
		sess, err := o.preflightPeripheral(ctx, rec, ComponentKeyboard, peripheral.RoleKeyboard, *o.Cfg.Devices.Keyboard.Selector, *hostSpec.Channels.Keyboard)
		if err != nil {
			o.finalize(rec, OverallFailed, err)
			return rec, fmt.Errorf("%w: %v", ErrPreflight, err)
		}
		kbSess = sess
	}

	if opts.DryRun {
		o.finalize(rec, OverallDryRun, nil)
		return rec, nil
	}

	// Persist intended target + preflight observations before first write.
	_ = o.saveState(rec)

	var firstErr error
	anyAttempted := false
	anySucceeded := false

	// 1. Display
	if rec.Components[ComponentDisplay].Selected {
		anyAttempted = true
		err := o.executeDisplay(ctx, rec, resolvedDisplaySelector, *hostSpec.DisplayInput)
		_ = o.saveState(rec)
		if err != nil {
			firstErr = err
			status := rec.Components[ComponentDisplay].Status
			if status == StatusUncertain {
				o.finalize(rec, OverallUncertain, firstErr)
			} else {
				o.finalize(rec, OverallFailed, firstErr)
			}
			return rec, firstErr
		}
		anySucceeded = true
	}

	// 2. Mouse
	if rec.Components[ComponentMouse].Selected {
		anyAttempted = true
		err := o.executePeripheral(ctx, rec, ComponentMouse, mouseSess, *hostSpec.Channels.Mouse)
		_ = mouseSess.Close()
		mouseSess = nil
		_ = o.saveState(rec)
		if err != nil {
			firstErr = err
			overall := OverallFailed
			if anySucceeded {
				overall = OverallPartial
			}
			if rec.Components[ComponentMouse].Status == StatusUncertain {
				overall = OverallUncertain
			}
			o.finalize(rec, overall, firstErr)
			return rec, firstErr
		}
		anySucceeded = true
	}

	// 3. Keyboard
	if rec.Components[ComponentKeyboard].Selected {
		anyAttempted = true
		err := o.executePeripheral(ctx, rec, ComponentKeyboard, kbSess, *hostSpec.Channels.Keyboard)
		_ = kbSess.Close()
		kbSess = nil
		_ = o.saveState(rec)
		if err != nil {
			firstErr = err
			overall := OverallFailed
			if anySucceeded {
				overall = OverallPartial
			}
			if rec.Components[ComponentKeyboard].Status == StatusUncertain {
				overall = OverallUncertain
			}
			o.finalize(rec, overall, firstErr)
			return rec, firstErr
		}
		anySucceeded = true
	}

	if !anyAttempted {
		o.finalize(rec, OverallFailed, fmt.Errorf("no components selected"))
		return rec, fmt.Errorf("no components selected")
	}

	o.finalize(rec, OverallCompletedSubmission, nil)
	return rec, nil
}

// Toggle implements the two-host toggle rule from PLAN.md Section 9.9.
func (o *Orchestrator) Toggle(ctx context.Context, dryRun bool) (*OperationRecord, error) {
	target, err := o.Cfg.OtherHost()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidTarget, err)
	}

	localSpec := o.Cfg.Hosts[o.Cfg.LocalHost]

	// Verify both peripherals are reachable and currently on expected local slots before toggling.
	mouseSess, err := o.Peripherals.ResolveAndPreflight(ctx, peripheral.RoleMouse, *o.Cfg.Devices.Mouse.Selector, *o.Cfg.Hosts[target].Channels.Mouse)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPreflight, err)
	}
	mouseChan := mouseSess.ProbeState().HostInfo.CurrentChannel
	_ = mouseSess.Close()
	if mouseChan != *localSpec.Channels.Mouse {
		return nil, fmt.Errorf("%w: mouse reports active channel %d, expected local_host (%s) channel %d",
			ErrMixedState, mouseChan, o.Cfg.LocalHost, *localSpec.Channels.Mouse)
	}

	kbSess, err := o.Peripherals.ResolveAndPreflight(ctx, peripheral.RoleKeyboard, *o.Cfg.Devices.Keyboard.Selector, *o.Cfg.Hosts[target].Channels.Keyboard)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPreflight, err)
	}
	kbChan := kbSess.ProbeState().HostInfo.CurrentChannel
	_ = kbSess.Close()
	if kbChan != *localSpec.Channels.Keyboard {
		return nil, fmt.Errorf("%w: keyboard reports active channel %d, expected local_host (%s) channel %d",
			ErrMixedState, kbChan, o.Cfg.LocalHost, *localSpec.Channels.Keyboard)
	}

	return o.Switch(ctx, SwitchOptions{
		TargetHost: target,
		DryRun:     dryRun,
	})
}

// LoadState reads the last persisted OperationRecord from StatePath (returns nil, nil if absent).
func (o *Orchestrator) LoadState() (*OperationRecord, error) {
	if o.StatePath == "" {
		return nil, nil
	}
	data, err := os.ReadFile(o.StatePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var rec OperationRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (o *Orchestrator) resolveSelection(only []Component) ([]Component, error) {
	order := []Component{ComponentDisplay, ComponentMouse, ComponentKeyboard}
	if len(only) == 0 {
		return order, nil
	}
	var out []Component
	for _, c := range order {
		if slices.Contains(only, c) {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("empty component selection")
	}
	return out, nil
}

func (o *Orchestrator) preflightDisplay(ctx context.Context, rec *OperationRecord) (string, error) {
	displays, err := o.Display.List(ctx)
	if err != nil {
		return "", fmt.Errorf("display list failed: %w", err)
	}
	sel := strings.TrimSpace(*o.Cfg.Display.Selector)
	var matches []display.Info
	for _, d := range displays {
		if d.SystemUUID == sel || d.EDIDUUID == sel || d.DisplayID == sel || d.AlphanumericSN == sel {
			matches = append(matches, d)
		}
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("display selector %q not found", sel)
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("display selector %q matched %d displays", sel, len(matches))
	}

	m1ddcTarget := matches[0].SystemUUID
	if m1ddcTarget == "" {
		m1ddcTarget = matches[0].DisplayID
	}
	if m1ddcTarget == "" {
		m1ddcTarget = sel
	}

	comp := rec.Components[ComponentDisplay]
	if _, vcp, err := o.Display.GetInput(ctx, m1ddcTarget); err == nil {
		comp.ObservedBefore = fmt.Sprintf("input=%d (%s)", vcp, matches[0].ProductName)
	} else {
		comp.ObservedBefore = fmt.Sprintf("%s (input readback unavailable)", matches[0].ProductName)
	}
	rec.Components[ComponentDisplay] = comp
	return m1ddcTarget, nil
}

func (o *Orchestrator) preflightPeripheral(
	ctx context.Context,
	rec *OperationRecord,
	comp Component,
	role peripheral.Role,
	selector string,
	targetChannel int,
) (PeripheralSession, error) {
	sess, err := o.Peripherals.ResolveAndPreflight(ctx, role, selector, targetChannel)
	if err != nil {
		return nil, err
	}
	st := sess.ProbeState()
	c := rec.Components[comp]
	c.ObservedBefore = fmt.Sprintf("%s channel=%d/%d (ChangeHost=0x%02x)",
		st.Device.Product, st.HostInfo.CurrentChannel, st.HostInfo.NumHosts, st.ChangeHost.Index)
	rec.Components[comp] = c
	return sess, nil
}

func (o *Orchestrator) executeDisplay(ctx context.Context, rec *OperationRecord, m1ddcSelector string, targetInput int) error {
	start := time.Now()
	err := o.Display.SetInput(ctx, m1ddcSelector, targetInput)
	dur := time.Since(start).Milliseconds()

	comp := rec.Components[ComponentDisplay]
	comp.DurationMs = dur
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			comp.Status = StatusUncertain
			comp.Error = err.Error()
			comp.Evidence = "m1ddc timed out after invocation"
		} else {
			comp.Status = StatusFailed
			comp.Error = err.Error()
		}
		rec.Components[ComponentDisplay] = comp
		o.Logger.Error("component_switch", "op_id", rec.OperationID, "component", ComponentDisplay, "status", comp.Status, "duration_ms", dur, "err", err)
		return err
	}

	comp.Status = StatusSubmitted
	comp.Evidence = fmt.Sprintf("m1ddc set input %d exited 0", targetInput)
	rec.Components[ComponentDisplay] = comp
	o.Logger.Info("component_switch", "op_id", rec.OperationID, "component", ComponentDisplay, "status", comp.Status, "duration_ms", dur, "evidence", comp.Evidence)
	return nil
}

func (o *Orchestrator) executePeripheral(
	ctx context.Context,
	rec *OperationRecord,
	comp Component,
	sess PeripheralSession,
	targetChannel int,
) error {
	start := time.Now()
	res, err := sess.SwitchChannel(ctx, targetChannel)
	dur := time.Since(start).Milliseconds()

	c := rec.Components[comp]
	c.DurationMs = dur
	if err != nil {
		c.Status = StatusFailed
		c.Error = err.Error()
		rec.Components[comp] = c
		o.Logger.Error("component_switch", "op_id", rec.OperationID, "component", comp, "status", c.Status, "duration_ms", dur, "err", err)
		return err
	}

	switch res.Outcome {
	case hidpp.SetHostAcknowledged:
		c.Status = StatusAcknowledged
	case hidpp.SetHostDisconnected, hidpp.SetHostTimeout:
		c.Status = StatusSubmitted
	default:
		c.Status = StatusSubmitted
	}
	c.Evidence = fmt.Sprintf("%s (%s)", res.Outcome, res.Detail)
	rec.Components[comp] = c
	o.Logger.Info("component_switch", "op_id", rec.OperationID, "component", comp, "status", c.Status, "duration_ms", dur, "evidence", c.Evidence)
	return nil
}

func (o *Orchestrator) finalize(rec *OperationRecord, overall OverallStatus, err error) {
	now := time.Now().UTC()
	rec.FinishedAt = &now
	rec.Overall = overall
	rec.InProgress = false
	if err != nil {
		rec.Error = err.Error()
	}
	if !rec.DryRun {
		_ = o.saveState(rec)
	}
	o.Logger.Info("switch_finish", "op_id", rec.OperationID, "overall", overall, "err", rec.Error)
}

func (o *Orchestrator) saveState(rec *OperationRecord) error {
	if o.StatePath == "" {
		return nil
	}
	dir := filepath.Dir(o.StatePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "state-*.json.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, o.StatePath)
}

func (o *Orchestrator) acquireLock() (func(), error) {
	if o.LockPath == "" {
		return func() {}, nil
	}
	if err := os.MkdirAll(filepath.Dir(o.LockPath), 0o700); err != nil {
		return nil, fmt.Errorf("create lock dir: %w", err)
	}
	f, err := os.OpenFile(o.LockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrBusy
		}
		return nil, fmt.Errorf("acquire lock: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func newOperationID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"gokvm/internal/config"
	"gokvm/internal/display"
	"gokvm/internal/hid"
	"gokvm/internal/hidpp"
	"gokvm/internal/peripheral"
)

type fakeDisplay struct {
	listRes  []display.Info
	listErr  error
	getInput int
	getErr   error
	setErr   error
	setCalls []int
}

func (f *fakeDisplay) List(ctx context.Context) ([]display.Info, error) {
	return f.listRes, f.listErr
}

func (f *fakeDisplay) GetInput(ctx context.Context, selector string) (int, int, error) {
	return f.getInput, f.getInput, f.getErr
}

func (f *fakeDisplay) SetInput(ctx context.Context, selector string, input int) error {
	f.setCalls = append(f.setCalls, input)
	return f.setErr
}

type fakeSession struct {
	state      peripheral.ProbeState
	switchRes  hidpp.SetHostResult
	switchErr  error
	switchChan []int
}

func (s *fakeSession) ProbeState() peripheral.ProbeState { return s.state }
func (s *fakeSession) SwitchChannel(ctx context.Context, ch int) (hidpp.SetHostResult, error) {
	s.switchChan = append(s.switchChan, ch)
	return s.switchRes, s.switchErr
}
func (s *fakeSession) Close() error { return nil }

type fakeResolver struct {
	sessions map[peripheral.Role]*fakeSession
	errs     map[peripheral.Role]error
}

func (r *fakeResolver) ResolveAndPreflight(ctx context.Context, role peripheral.Role, selector string, targetChannel int) (PeripheralSession, error) {
	if err := r.errs[role]; err != nil {
		return nil, err
	}
	return r.sessions[role], nil
}

func testConfig() *config.Config {
	dispSel := "DISP-UUID"
	mSel := "MOUSE-SN"
	kSel := "KB-SN"
	in17, in18 := 17, 18
	m1, m2 := 1, 2
	k1, k2 := 1, 2
	reqAll := true
	return &config.Config{
		Version:   1,
		LocalHost: "macmini",
		Display:   config.DisplayConfig{Backend: "m1ddc", Executable: "/opt/homebrew/bin/m1ddc", Selector: &dispSel},
		Devices: config.DevicesConfig{
			Mouse:    config.DeviceSelector{Selector: &mSel},
			Keyboard: config.DeviceSelector{Selector: &kSel},
		},
		Hosts: map[string]config.HostSpec{
			"macbook": {DisplayInput: &in17, Channels: config.HostChannels{Mouse: &m2, Keyboard: &k2}},
			"macmini": {DisplayInput: &in18, Channels: config.HostChannels{Mouse: &m1, Keyboard: &k1}},
		},
		Switching: config.SwitchingConfig{Order: []string{"display", "mouse", "keyboard"}, RequireAllDevices: &reqAll},
	}
}

func newTestOrch(t *testing.T, disp *fakeDisplay, res *fakeResolver) *Orchestrator {
	t.Helper()
	dir := t.TempDir()
	return &Orchestrator{
		Cfg:         testConfig(),
		Display:     disp,
		Peripherals: res,
		StatePath:   filepath.Join(dir, "state.json"),
		LockPath:    filepath.Join(dir, "gokvm.lock"),
		Logger:      New(testConfig(), "", "", nil).Logger,
	}
}

func TestPreflightFailurePerformsZeroWrites(t *testing.T) {
	disp := &fakeDisplay{
		listRes:  []display.Info{{SystemUUID: "DISP-UUID", ProductName: "DELL"}},
		getInput: 18,
	}
	mSess := &fakeSession{
		state: peripheral.ProbeState{Role: peripheral.RoleMouse, Device: hid.DeviceInfo{Product: "MX Master 3"}, HostInfo: hidpp.HostInfo{NumHosts: 3, CurrentChannel: 1}},
	}
	res := &fakeResolver{
		sessions: map[peripheral.Role]*fakeSession{peripheral.RoleMouse: mSess},
		errs:     map[peripheral.Role]error{peripheral.RoleKeyboard: peripheral.ErrNotFound},
	}
	o := newTestOrch(t, disp, res)

	rec, err := o.Switch(context.Background(), SwitchOptions{TargetHost: "macbook"})
	if !errors.Is(err, ErrPreflight) {
		t.Fatalf("expected ErrPreflight, got %v", err)
	}
	if len(disp.setCalls) != 0 || len(mSess.switchChan) != 0 {
		t.Fatalf("expected zero hardware writes on preflight failure, got display=%v mouse=%v", disp.setCalls, mSess.switchChan)
	}
	if rec.Overall != OverallFailed {
		t.Fatalf("Overall = %q, want %q", rec.Overall, OverallFailed)
	}
}

func TestDisplayFailureStopsBeforePeripherals(t *testing.T) {
	disp := &fakeDisplay{
		listRes: []display.Info{{SystemUUID: "DISP-UUID", ProductName: "DELL"}},
		setErr:  errors.New("m1ddc failed"),
	}
	mSess := &fakeSession{
		state: peripheral.ProbeState{Role: peripheral.RoleMouse, HostInfo: hidpp.HostInfo{NumHosts: 3, CurrentChannel: 1}},
	}
	kSess := &fakeSession{
		state: peripheral.ProbeState{Role: peripheral.RoleKeyboard, HostInfo: hidpp.HostInfo{NumHosts: 3, CurrentChannel: 1}},
	}
	res := &fakeResolver{
		sessions: map[peripheral.Role]*fakeSession{
			peripheral.RoleMouse:    mSess,
			peripheral.RoleKeyboard: kSess,
		},
	}
	o := newTestOrch(t, disp, res)

	rec, err := o.Switch(context.Background(), SwitchOptions{TargetHost: "macbook"})
	if err == nil {
		t.Fatal("expected error")
	}
	if len(mSess.switchChan) != 0 || len(kSess.switchChan) != 0 {
		t.Fatalf("expected peripherals untouched on display failure")
	}
	if rec.Overall != OverallFailed || rec.Components[ComponentDisplay].Status != StatusFailed {
		t.Fatalf("unexpected record: %+v", rec)
	}
}

func TestMouseFailureAfterDisplayRecordsPartial(t *testing.T) {
	disp := &fakeDisplay{
		listRes: []display.Info{{SystemUUID: "DISP-UUID", ProductName: "DELL"}},
	}
	mSess := &fakeSession{
		state:     peripheral.ProbeState{Role: peripheral.RoleMouse, HostInfo: hidpp.HostInfo{NumHosts: 3, CurrentChannel: 1}},
		switchErr: errors.New("write error"),
	}
	kSess := &fakeSession{
		state: peripheral.ProbeState{Role: peripheral.RoleKeyboard, HostInfo: hidpp.HostInfo{NumHosts: 3, CurrentChannel: 1}},
	}
	res := &fakeResolver{
		sessions: map[peripheral.Role]*fakeSession{
			peripheral.RoleMouse:    mSess,
			peripheral.RoleKeyboard: kSess,
		},
	}
	o := newTestOrch(t, disp, res)

	rec, err := o.Switch(context.Background(), SwitchOptions{TargetHost: "macbook"})
	if err == nil {
		t.Fatal("expected error")
	}
	if rec.Overall != OverallPartial {
		t.Fatalf("Overall = %q, want %q", rec.Overall, OverallPartial)
	}
	if len(kSess.switchChan) != 0 {
		t.Fatalf("keyboard should not be touched after mouse failure")
	}
}

func TestSuccessfulOnlyMouseSwitchAndStatePersistence(t *testing.T) {
	disp := &fakeDisplay{}
	mSess := &fakeSession{
		state:     peripheral.ProbeState{Role: peripheral.RoleMouse, HostInfo: hidpp.HostInfo{NumHosts: 3, CurrentChannel: 1}},
		switchRes: hidpp.SetHostResult{TargetSlot: 1, TargetChannel: 2, Outcome: hidpp.SetHostDisconnected, Detail: "endpoint removed"},
	}
	res := &fakeResolver{
		sessions: map[peripheral.Role]*fakeSession{peripheral.RoleMouse: mSess},
	}
	o := newTestOrch(t, disp, res)

	rec, err := o.Switch(context.Background(), SwitchOptions{
		TargetHost: "macbook",
		Only:       []Component{ComponentMouse},
	})
	if err != nil {
		t.Fatalf("Switch() error = %v", err)
	}
	if rec.Overall != OverallCompletedSubmission {
		t.Fatalf("Overall = %q, want %q", rec.Overall, OverallCompletedSubmission)
	}
	if rec.Components[ComponentMouse].Status != StatusSubmitted {
		t.Fatalf("mouse status = %q, want %q", rec.Components[ComponentMouse].Status, StatusSubmitted)
	}
	loaded, err := o.LoadState()
	if err != nil || loaded == nil || loaded.OperationID != rec.OperationID {
		t.Fatalf("LoadState() = (%+v, %v), want matching op %s", loaded, err, rec.OperationID)
	}
}

func TestLocalHostPolicy(t *testing.T) {
	disp := &fakeDisplay{listRes: []display.Info{{SystemUUID: "DISP-UUID", ProductName: "DELL"}}}
	res := &fakeResolver{}
	o := newTestOrch(t, disp, res)

	if _, err := o.Switch(context.Background(), SwitchOptions{TargetHost: "macmini"}); !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("expected ErrInvalidTarget for switching peripherals to self, got %v", err)
	}
	rec, err := o.Switch(context.Background(), SwitchOptions{
		TargetHost: "macmini",
		Only:       []Component{ComponentDisplay},
	})
	if err != nil || rec.Overall != OverallCompletedSubmission {
		t.Fatalf("expected --only display to local_host to succeed, got (%+v, %v)", rec, err)
	}
}

func TestToggleDetectsMixedState(t *testing.T) {
	disp := &fakeDisplay{listRes: []display.Info{{SystemUUID: "DISP-UUID", ProductName: "DELL"}}}
	mSess := &fakeSession{
		state: peripheral.ProbeState{Role: peripheral.RoleMouse, HostInfo: hidpp.HostInfo{NumHosts: 3, CurrentChannel: 2}},
	}
	kSess := &fakeSession{
		state: peripheral.ProbeState{Role: peripheral.RoleKeyboard, HostInfo: hidpp.HostInfo{NumHosts: 3, CurrentChannel: 1}},
	}
	res := &fakeResolver{
		sessions: map[peripheral.Role]*fakeSession{
			peripheral.RoleMouse:    mSess,
			peripheral.RoleKeyboard: kSess,
		},
	}
	o := newTestOrch(t, disp, res)

	_, err := o.Toggle(context.Background(), false)
	if !errors.Is(err, ErrMixedState) {
		t.Fatalf("expected ErrMixedState, got %v", err)
	}
}

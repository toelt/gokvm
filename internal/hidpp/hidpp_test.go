package hidpp

import (
	"context"
	"errors"
	"testing"
	"time"

	"gokvm/internal/hid"
)

type fakeDevice struct {
	written [][]byte
	reads   [][]byte
	readIdx int
}

func (f *fakeDevice) WriteReport(report []byte) error {
	cp := make([]byte, len(report))
	copy(cp, report)
	f.written = append(f.written, cp)
	return nil
}

func (f *fakeDevice) ReadReport(timeout time.Duration) ([]byte, error) {
	if f.readIdx >= len(f.reads) {
		return nil, hid.ErrTimeout
	}
	r := f.reads[f.readIdx]
	f.readIdx++
	return r, nil
}

func (f *fakeDevice) Close() error { return nil }

type scriptedDevice struct {
	written  [][]byte
	writeErr error
	step     func(idx int) ([]byte, error)
	idx      int
}

func (s *scriptedDevice) WriteReport(report []byte) error {
	if s.writeErr != nil {
		return s.writeErr
	}
	cp := make([]byte, len(report))
	copy(cp, report)
	s.written = append(s.written, cp)
	return nil
}

func (s *scriptedDevice) ReadReport(timeout time.Duration) ([]byte, error) {
	r, err := s.step(s.idx)
	s.idx++
	return r, err
}

func (s *scriptedDevice) Close() error { return nil }

func TestPingIgnoresUnrelatedNotifications(t *testing.T) {
	dev := &fakeDevice{
		reads: [][]byte{
			// Unrelated mouse report (report ID 0x02)
			{0x02, 0x00, 0x01, 0x02, 0x00, 0x00, 0x00},
			// Unrelated HID++ notification (swID = 0)
			{0x11, 0xFF, 0x05, 0x00, 0x01, 0x02, 0x03, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
			// Matching ping reply: swID starts at 0x0A -> nextSwID is 0x0B, func 0x01 -> 0x1B
			{0x11, 0xFF, 0x00, 0x1B, 0x04, 0x05, 0xAA, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		},
	}

	c := NewClient(dev, DeviceIndexBLE)
	ver, err := c.Ping(context.Background())
	if err != nil {
		t.Fatalf("Ping() error = %v", err)
	}
	if ver.Major != 4 || ver.Minor != 5 {
		t.Fatalf("Ping() = %+v, want 4.5", ver)
	}
	if len(dev.written) != 1 || len(dev.written[0]) != LongReportLen {
		t.Fatalf("expected 1 long report write, got %d", len(dev.written))
	}
	if dev.written[0][0] != LongReportID || dev.written[0][1] != DeviceIndexBLE || dev.written[0][2] != 0x00 || dev.written[0][3] != 0x1B {
		t.Fatalf("unexpected request header: %x", dev.written[0][:7])
	}
}

func TestGetFeatureIndexAndHostInfo(t *testing.T) {
	dev := &fakeDevice{
		reads: [][]byte{
			// GetFeatureIndex(0x1814): swID=0x0B, func=0x00 -> 0x0B; resolved index=0x09, type=0x00, ver=0x01
			{0x11, 0xFF, 0x00, 0x0B, 0x09, 0x00, 0x01, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
			// GetHostInfo(0x09): swID=0x0C, func=0x00 -> 0x0C; numHosts=3, currentHost=1 (channel 2), flags=0x01
			{0x11, 0xFF, 0x09, 0x0C, 0x03, 0x01, 0x01, 0x00, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		},
	}

	c := NewClient(dev, DeviceIndexBLE)
	feat, err := c.GetFeatureIndex(context.Background(), FeatureChangeHost)
	if err != nil {
		t.Fatalf("GetFeatureIndex() error = %v", err)
	}
	if feat.Index != 0x09 || feat.Version != 0x01 {
		t.Fatalf("unexpected feature info: %+v", feat)
	}

	hostInfo, err := c.GetHostInfo(context.Background(), feat.Index)
	if err != nil {
		t.Fatalf("GetHostInfo() error = %v", err)
	}
	if hostInfo.NumHosts != 3 || hostInfo.CurrentHost != 1 || hostInfo.CurrentChannel != 2 {
		t.Fatalf("unexpected host info: %+v", hostInfo)
	}
}

func TestProtocolErrorParsing(t *testing.T) {
	dev := &fakeDevice{
		reads: [][]byte{
			// Error reply for feature=0x09, funcSwID=0x0B, error=0x02 (invalid argument)
			{0x11, 0xFF, 0xFF, 0x09, 0x0B, 0x02, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		},
	}

	c := NewClient(dev, DeviceIndexBLE)
	_, err := c.GetHostInfo(context.Background(), 0x09)
	var protoErr *ProtocolError
	if !errors.As(err, &protoErr) {
		t.Fatalf("expected ProtocolError, got %v", err)
	}
	if protoErr.Code != 0x02 {
		t.Fatalf("expected error code 0x02, got 0x%02x", protoErr.Code)
	}
}

func TestSetCurrentHostAcknowledged(t *testing.T) {
	dev := &fakeDevice{
		reads: [][]byte{
			// swID starts at 0x0A -> 0x0B, func 0x01 -> 0x1B
			{0x11, 0xFF, 0x0A, 0x1B, 0x00, 0x00, 0x00, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		},
	}
	c := NewClient(dev, DeviceIndexBLE)
	res, err := c.SetCurrentHost(context.Background(), 0x0A, 1)
	if err != nil {
		t.Fatalf("SetCurrentHost() error = %v", err)
	}
	if res.Outcome != SetHostAcknowledged || res.TargetSlot != 1 || res.TargetChannel != 2 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(dev.written) != 1 {
		t.Fatalf("expected exactly 1 write, got %d", len(dev.written))
	}
	if dev.written[0][2] != 0x0A || dev.written[0][3] != 0x1B || dev.written[0][4] != 1 {
		t.Fatalf("unexpected setCurrentHost frame: %x", dev.written[0][:6])
	}
}

func TestSetCurrentHostDisconnectAfterWrite(t *testing.T) {
	dev := &scriptedDevice{
		step: func(idx int) ([]byte, error) {
			return nil, hid.ErrDeviceRemoved
		},
	}
	c := NewClient(dev, DeviceIndexBLE)
	res, err := c.SetCurrentHost(context.Background(), 0x0A, 2)
	if err != nil {
		t.Fatalf("expected nil error on post-write disconnect, got %v", err)
	}
	if res.Outcome != SetHostDisconnected {
		t.Fatalf("Outcome = %q, want %q", res.Outcome, SetHostDisconnected)
	}
	if len(dev.written) != 1 {
		t.Fatalf("must never retry host-change write; got %d writes", len(dev.written))
	}
}

func TestSetCurrentHostTimeoutAfterWriteNeverRetries(t *testing.T) {
	dev := &scriptedDevice{
		step: func(idx int) ([]byte, error) {
			return nil, hid.ErrTimeout
		},
	}
	c := NewClient(dev, DeviceIndexBLE)
	res, err := c.SetCurrentHost(context.Background(), 0x0A, 1)
	if err != nil {
		t.Fatalf("expected nil error on post-write timeout, got %v", err)
	}
	if res.Outcome != SetHostTimeout {
		t.Fatalf("Outcome = %q, want %q", res.Outcome, SetHostTimeout)
	}
	if len(dev.written) != 1 {
		t.Fatalf("must never retry host-change write; got %d writes", len(dev.written))
	}
}

func TestSetCurrentHostProtocolError(t *testing.T) {
	dev := &fakeDevice{
		reads: [][]byte{
			{0x11, 0xFF, 0xFF, 0x0A, 0x1B, 0x03, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		},
	}
	c := NewClient(dev, DeviceIndexBLE)
	_, err := c.SetCurrentHost(context.Background(), 0x0A, 5)
	var protoErr *ProtocolError
	if !errors.As(err, &protoErr) || protoErr.Code != 0x03 {
		t.Fatalf("expected ProtocolError 0x03, got %v", err)
	}
}

type flakyTransientDevice struct {
	writes int
	reads  [][]byte
}

func (f *flakyTransientDevice) WriteReport(report []byte) error {
	f.writes++
	if f.writes == 1 {
		return hid.ErrTransient
	}
	return nil
}

func (f *flakyTransientDevice) ReadReport(timeout time.Duration) ([]byte, error) {
	return f.reads[0], nil
}

func (f *flakyTransientDevice) Close() error { return nil }

func TestReadOnlyQueryRetriesTransientWriteError(t *testing.T) {
	dev := &flakyTransientDevice{
		reads: [][]byte{
			// 1st attempt fails on write (swID=0x0B), 2nd attempt succeeds (swID=0x0C, func=0x01 -> 0x1C)
			{0x11, 0xFF, 0x00, 0x1C, 0x04, 0x05, 0xAA, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		},
	}
	c := NewClient(dev, DeviceIndexBLE)
	ver, err := c.Ping(context.Background())
	if err != nil {
		t.Fatalf("Ping() error = %v", err)
	}
	if ver.Major != 4 || ver.Minor != 5 || dev.writes != 2 {
		t.Fatalf("unexpected result: ver=%+v writes=%d", ver, dev.writes)
	}
}

package service

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gokvm/internal/orchestrator"
)

type fakeHandler struct {
	toggleCalls int
	switchCalls int
}

func (f *fakeHandler) Switch(ctx context.Context, opts orchestrator.SwitchOptions) (*orchestrator.OperationRecord, error) {
	f.switchCalls++
	return &orchestrator.OperationRecord{
		OperationID: "sw-1",
		TargetHost:  opts.TargetHost,
		Overall:     orchestrator.OverallCompletedSubmission,
	}, nil
}

func (f *fakeHandler) Toggle(ctx context.Context, dryRun bool) (*orchestrator.OperationRecord, error) {
	f.toggleCalls++
	return &orchestrator.OperationRecord{
		OperationID: "tg-1",
		TargetHost:  "macbook",
		Overall:     orchestrator.OverallCompletedSubmission,
	}, nil
}

func TestServerAndClientIPC(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "gokvm-svc-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sock := filepath.Join(dir, "gokvm.sock")
	lock := filepath.Join(dir, "gokvm-daemon.lock")

	h := &fakeHandler{}
	srv := &Server{
		SocketPath: sock,
		LockPath:   lock,
		Handler:    h,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Run(ctx)
	}()

	// Wait briefly for listener to bind.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sock); err == nil {
			if running, _ := IsDaemonRunning(lock); running {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}

	resp, err := Send(ctx, sock, Request{Action: "toggle"})
	if err != nil {
		t.Fatalf("Send(toggle) error = %v", err)
	}
	if resp.Record == nil || resp.Record.OperationID != "tg-1" || h.toggleCalls != 1 {
		t.Fatalf("unexpected toggle response: %+v", resp)
	}

	resp2, err := Send(ctx, sock, Request{Action: "switch", TargetHost: "macmini"})
	if err != nil {
		t.Fatalf("Send(switch) error = %v", err)
	}
	if resp2.Record == nil || resp2.Record.TargetHost != "macmini" || h.switchCalls != 1 {
		t.Fatalf("unexpected switch response: %+v", resp2)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Server.Run() error = %v", err)
	}
}

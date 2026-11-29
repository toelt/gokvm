// Package service runs the local single-owner daemon over a per-user Unix-domain socket.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"gokvm/internal/orchestrator"
)

const ProtocolVersion = 1

var ErrDaemonUnreachable = errors.New("daemon lock is held but service socket is unreachable")

// Request is the versioned JSON-line IPC command accepted by the daemon.
type Request struct {
	Version    int                      `json:"version"`
	Action     string                   `json:"action"` // "toggle" | "switch"
	TargetHost string                   `json:"target_host,omitempty"`
	Only       []orchestrator.Component `json:"only,omitempty"`
	DryRun     bool                     `json:"dry_run,omitempty"`
}

// Response is returned by the daemon for a Request.
type Response struct {
	Record *orchestrator.OperationRecord `json:"record,omitempty"`
	Error  string                        `json:"error,omitempty"`
	Code   string                        `json:"code,omitempty"` // "invalid" | "preflight" | "busy" | "partial" | "uncertain" | "failed"
}

// Handler executes validated IPC requests (typically backed by *orchestrator.Orchestrator).
type Handler interface {
	Switch(ctx context.Context, opts orchestrator.SwitchOptions) (*orchestrator.OperationRecord, error)
	Toggle(ctx context.Context, dryRun bool) (*orchestrator.OperationRecord, error)
}

// Server owns the daemon lock and Unix-domain socket listener.
type Server struct {
	SocketPath string
	LockPath   string
	Handler    Handler
	Logger     *slog.Logger
}

// Run acquires the daemon lock, listens on SocketPath (0600), and serves requests until ctx is canceled.
func (s *Server) Run(ctx context.Context) error {
	unlock, err := acquireDaemonLock(s.LockPath)
	if err != nil {
		return err
	}
	defer unlock()

	if err := os.MkdirAll(filepath.Dir(s.SocketPath), 0o700); err != nil {
		return fmt.Errorf("service: create socket dir: %w", err)
	}
	// Remove stale socket file now that we hold the daemon lock.
	_ = os.Remove(s.SocketPath)

	ln, err := net.Listen("unix", s.SocketPath)
	if err != nil {
		return fmt.Errorf("service: listen %q: %w", s.SocketPath, err)
	}
	_ = os.Chmod(s.SocketPath, 0o600)
	defer func() {
		_ = ln.Close()
		_ = os.Remove(s.SocketPath)
	}()

	s.Logger.Info("daemon_listening", "socket", s.SocketPath)

	var wg sync.WaitGroup
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			s.Logger.Error("daemon_accept_error", "err", err)
			continue
		}
		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			s.handleConn(ctx, c)
		}(conn)
	}

	wg.Wait()
	return nil
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(25 * time.Second))

	var req Request
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		_ = json.NewEncoder(conn).Encode(Response{Error: fmt.Sprintf("invalid request: %v", err), Code: "invalid"})
		return
	}
	if req.Version != ProtocolVersion {
		_ = json.NewEncoder(conn).Encode(Response{Error: fmt.Sprintf("unsupported protocol version %d", req.Version), Code: "invalid"})
		return
	}

	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	var (
		rec *orchestrator.OperationRecord
		err error
	)
	switch req.Action {
	case "toggle":
		rec, err = s.Handler.Toggle(reqCtx, req.DryRun)
	case "switch":
		rec, err = s.Handler.Switch(reqCtx, orchestrator.SwitchOptions{
			TargetHost: req.TargetHost,
			Only:       req.Only,
			DryRun:     req.DryRun,
		})
	default:
		_ = json.NewEncoder(conn).Encode(Response{Error: fmt.Sprintf("unknown action %q", req.Action), Code: "invalid"})
		return
	}

	resp := Response{Record: rec}
	if err != nil {
		resp.Error = err.Error()
		resp.Code = classifyError(rec, err)
	}
	_ = json.NewEncoder(conn).Encode(resp)
}

func classifyError(rec *orchestrator.OperationRecord, err error) string {
	switch {
	case errors.Is(err, orchestrator.ErrInvalidTarget), errors.Is(err, orchestrator.ErrMixedState):
		return "invalid"
	case errors.Is(err, orchestrator.ErrPreflight):
		return "preflight"
	case errors.Is(err, orchestrator.ErrBusy):
		return "busy"
	case rec != nil && rec.Overall == orchestrator.OverallUncertain:
		return "uncertain"
	case rec != nil && rec.Overall == orchestrator.OverallPartial:
		return "partial"
	default:
		return "failed"
	}
}

func acquireDaemonLock(lockPath string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, fmt.Errorf("service: create lock dir: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("service: open lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("service: daemon is already running")
		}
		return nil, fmt.Errorf("service: acquire lock: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// IsDaemonRunning probes whether the daemon lock is currently held by another process.
func IsDaemonRunning(lockPath string) (bool, error) {
	f, err := os.OpenFile(lockPath, os.O_RDONLY, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return true, nil
		}
		return false, err
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, nil
}

// Send sends a Request to the running daemon over socketPath.
func Send(ctx context.Context, socketPath string, req Request) (*Response, error) {
	req.Version = ProtocolVersion
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDaemonUnreachable, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(25 * time.Second))

	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, fmt.Errorf("service: send request: %w", err)
	}
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return nil, fmt.Errorf("service: read response: %w", err)
	}
	return &resp, nil
}

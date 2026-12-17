package api

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// shortDir returns a temp dir with a short path: macOS limits unix socket
// paths to about 104 bytes.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ast")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func socketClient(path string) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}},
	}
}

type running struct {
	cancel context.CancelFunc
	done   chan error
}

func startServe(t *testing.T, path string) *running {
	t.Helper()
	s, err := New(fakeProvider{Status{LevelName: "ok"}}, &fakeCanceler{}, Options{SocketPath: path, ShutdownTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{cancel: cancel, done: make(chan error, 1)}
	go func() { r.done <- s.Serve(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	client := socketClient(path)
	for {
		// Ready means answering HTTP, which is after the mode is applied.
		if resp, err := client.Get("http://unix/v1/status"); err == nil {
			_ = resp.Body.Close()
			return r
		}
		select {
		case err := <-r.done:
			cancel()
			t.Fatalf("Serve returned early: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("server did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (r *running) stop(t *testing.T) {
	t.Helper()
	r.cancel()
	select {
	case err := <-r.done:
		if err != nil {
			t.Fatalf("Serve = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return")
	}
}

func TestServe_ModeAndRequest(t *testing.T) {
	path := filepath.Join(shortDir(t), "sub", "c.sock")
	r := startServe(t, path)
	defer r.stop(t)

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o660 {
		t.Fatalf("mode = %v", fi.Mode().Perm())
	}
	di, err := os.Stat(filepath.Dir(path))
	// The umask may only remove bits from 0750.
	if err != nil || di.Mode().Perm()&^0o750 != 0 {
		t.Fatalf("dir mode = %v, %v", di.Mode().Perm(), err)
	}
	resp, err := socketClient(path).Get("http://unix/v1/status")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestServe_ReplacesStaleSocket(t *testing.T) {
	path := filepath.Join(shortDir(t), "c.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close() // leaves the socket file behind, nobody listening
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("stale socket missing: %v", err)
	}
	r := startServe(t, path)
	r.stop(t)
}

func TestServe_LiveSocketIsKept(t *testing.T) {
	path := filepath.Join(shortDir(t), "c.sock")
	first := startServe(t, path)
	defer first.stop(t)

	s, _ := New(fakeProvider{}, &fakeCanceler{}, Options{SocketPath: path})
	err := s.Serve(context.Background())
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %v, want one naming %s", err, path)
	}
	resp, err := socketClient(path).Get("http://unix/v1/status")
	if err != nil {
		t.Fatalf("first server broken: %v", err)
	}
	_ = resp.Body.Close()
}

func TestServe_RegularFileIsNeverRemoved(t *testing.T) {
	path := filepath.Join(shortDir(t), "c.sock")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, _ := New(fakeProvider{}, &fakeCanceler{}, Options{SocketPath: path})
	if err := s.Serve(context.Background()); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %v", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "keep" {
		t.Fatalf("file changed: %q, %v", b, err)
	}
}

func TestServe_CleanStop(t *testing.T) {
	path := filepath.Join(shortDir(t), "c.sock")
	r := startServe(t, path)
	start := time.Now()
	r.stop(t)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("stop took %v", d)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("socket still there: %v", err)
	}
}

func TestServe_BadDirectory(t *testing.T) {
	dir := shortDir(t)
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s, _ := New(fakeProvider{}, &fakeCanceler{}, Options{SocketPath: filepath.Join(file, "c.sock")})
	if err := s.Serve(context.Background()); err == nil {
		t.Fatal("want error when the parent is a file")
	}
}

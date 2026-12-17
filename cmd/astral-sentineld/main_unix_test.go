//go:build unix

package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestRun_StopsOnSIGTERM: run sends READY=1 after its first tick, even with
// every source failing, then STOPPING=1 and exit 0 on SIGTERM.
func TestRun_StopsOnSIGTERM(t *testing.T) {
	notify := listenNotify(t)
	var stdout, stderr safeBuffer
	done := make(chan int, 1)
	go func() {
		done <- run(context.Background(), runArgs(t), noEnv, &stdout, &stderr)
	}()
	if got := notify.next(t); got != "READY=1" {
		t.Fatalf("first notification = %q, want READY=1", got)
	}
	waitForOutput(t, &stdout, "running") // the signal handler is registered by now
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 || !strings.Contains(stdout.String(), "stopped") {
			t.Fatalf("code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not stop on SIGTERM")
	}
	if got := notify.next(t); got != "STOPPING=1" {
		t.Errorf("notification after SIGTERM = %q, want STOPPING=1", got)
	}
}

// notifySocket is a temp $NOTIFY_SOCKET.
type notifySocket struct{ conn *net.UnixConn }

func listenNotify(t *testing.T) notifySocket {
	t.Helper()
	dir, err := os.MkdirTemp("", "ntf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "n.sock")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	t.Setenv("NOTIFY_SOCKET", path)
	t.Setenv("WATCHDOG_USEC", "")
	return notifySocket{conn}
}

func (n notifySocket) next(t *testing.T) string {
	t.Helper()
	buf := make([]byte, 64)
	_ = n.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	k, err := n.conn.Read(buf)
	if err != nil {
		t.Fatalf("no notification: %v", err)
	}
	return string(buf[:k])
}

// TestRun_BadConfigSendsNoReady: a config error exits 1 before READY=1.
func TestRun_BadConfigSendsNoReady(t *testing.T) {
	notify := listenNotify(t)
	path := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(path, []byte("version: 1\nsettings: {sample_interval: 10ms}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr safeBuffer
	if code := run(context.Background(), []string{"run", "--config", path}, noEnv, &safeBuffer{}, &stderr); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "settings.sample_interval") {
		t.Errorf("stderr = %q, want the validation error", stderr.String())
	}
	_ = notify.conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if n, err := notify.conn.Read(make([]byte, 64)); err == nil {
		t.Errorf("got a notification (%d bytes) from a bad config", n)
	}
}

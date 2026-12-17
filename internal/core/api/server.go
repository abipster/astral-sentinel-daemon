package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// staleDialTimeout bounds the liveness probe of an existing socket file.
const staleDialTimeout = time.Second

// Server is the control API server.
type Server struct {
	provider StatusProvider
	canceler Canceler
	opt      Options
	// cancelSlot holds one token while a canceler call is in flight.
	cancelSlot chan struct{}
}

// New builds a Server. A nil provider or canceler, or a negative duration,
// gives ErrBadOptions. Zero Options fields take their defaults.
func New(p StatusProvider, c Canceler, opt Options) (*Server, error) {
	if p == nil || c == nil {
		return nil, fmt.Errorf("%w: provider and canceler are required", ErrBadOptions)
	}
	if opt.CancelTimeout < 0 || opt.ReadHeaderTimeout < 0 || opt.ShutdownTimeout < 0 {
		return nil, fmt.Errorf("%w: negative duration", ErrBadOptions)
	}
	return &Server{provider: p, canceler: c, opt: opt.withDefaults(), cancelSlot: make(chan struct{}, 1)}, nil
}

// Serve listens on the socket and serves requests until ctx is done. It then
// shuts down gracefully, removes the socket file and returns nil.
func (s *Server) Serve(ctx context.Context) error {
	path := s.opt.SocketPath
	ln, ours, err := listenUnix(path, s.opt.SocketMode)
	if err != nil {
		return err
	}
	// The socket file is removed by removeOurs, and only if it is still ours,
	// so a replacement daemon's socket is never unlinked.
	ln.(*net.UnixListener).SetUnlinkOnClose(false)

	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: s.opt.ReadHeaderTimeout,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	select {
	case err := <-errc:
		_ = ln.Close()
		removeOurs(path, ours)
		return fmt.Errorf("api: serve %s: %w", path, err)
	case <-ctx.Done():
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), s.opt.ShutdownTimeout)
	defer cancel()
	err = srv.Shutdown(shutCtx)
	if err != nil {
		_ = srv.Close()
	}
	removeOurs(path, ours)
	if serr := <-errc; serr != nil && !errors.Is(serr, http.ErrServerClosed) && err == nil {
		err = serr
	}
	if err != nil {
		return fmt.Errorf("api: shutdown: %w", err)
	}
	return nil
}

// listenUnix listens on path with the given mode. The socket is bound in a
// private 0700 directory, chmodded, and only then linked into place, so it is
// never reachable with umask-derived permissions. It returns the file info of
// the linked socket.
func listenUnix(path string, mode os.FileMode) (net.Listener, os.FileInfo, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, nil, fmt.Errorf("api: create socket directory for %s: %w", path, err)
	}
	if err := removeStale(path); err != nil {
		return nil, nil, err
	}
	tmp, err := os.MkdirTemp(dir, ".ctl")
	if err != nil {
		return nil, nil, fmt.Errorf("api: create private directory for %s: %w", path, err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	tmpPath := filepath.Join(tmp, "s")
	ln, err := net.Listen("unix", tmpPath)
	if err != nil {
		return nil, nil, fmt.Errorf("api: listen for %s: %w", path, err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := os.Chmod(tmpPath, mode); err != nil {
		_ = ln.Close()
		return nil, nil, fmt.Errorf("api: chmod socket for %s: %w", path, err)
	}
	// Link fails if path exists, so a socket bound by a competing start is
	// never replaced.
	if err := os.Link(tmpPath, path); err != nil {
		_ = ln.Close()
		return nil, nil, fmt.Errorf("api: cannot bind %s (already in use?): %w", path, err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		_ = ln.Close()
		return nil, nil, fmt.Errorf("api: inspect %s: %w", path, err)
	}
	return ln, fi, nil
}

// removeOurs unlinks path only if it is still the socket we created.
func removeOurs(path string, ours os.FileInfo) {
	if fi, err := os.Lstat(path); err == nil && os.SameFile(fi, ours) {
		_ = os.Remove(path)
	}
}

// removeStale deletes a leftover socket file nobody listens on. It refuses to
// touch anything that is not a socket, and fails when a daemon is live or the
// probe is inconclusive.
func removeStale(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("api: inspect %s: %w", path, err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("api: %s exists and is not a socket", path)
	}
	conn, err := net.DialTimeout("unix", path, staleDialTimeout)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("api: %s is already in use by a running daemon", path)
	}
	// Only a refused connection proves nobody listens. A timeout, a
	// permission error or fd exhaustion says nothing about the other daemon.
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("api: cannot tell if %s is in use: %w", path, err)
	}
	// Remove only the file that was probed; a socket bound meanwhile stays.
	removeOurs(path, fi)
	return nil
}

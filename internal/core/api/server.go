package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// staleDialTimeout bounds the liveness probe of an existing socket file.
const staleDialTimeout = time.Second

// Server is the control API server.
type Server struct {
	provider StatusProvider
	canceler Canceler
	opt      Options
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
	return &Server{provider: p, canceler: c, opt: opt.withDefaults()}, nil
}

// Serve listens on the socket and serves requests until ctx is done. It then
// shuts down gracefully, removes the socket file and returns nil.
func (s *Server) Serve(ctx context.Context) error {
	path := s.opt.SocketPath
	ln, err := listenUnix(path, s.opt.SocketMode)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: s.opt.ReadHeaderTimeout,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	select {
	case err := <-errc:
		_ = os.Remove(path)
		return fmt.Errorf("api: serve %s: %w", path, err)
	case <-ctx.Done():
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), s.opt.ShutdownTimeout)
	defer cancel()
	err = srv.Shutdown(shutCtx)
	if err != nil {
		_ = srv.Close()
	}
	_ = os.Remove(path)
	if serr := <-errc; serr != nil && !errors.Is(serr, http.ErrServerClosed) && err == nil {
		err = serr
	}
	if err != nil {
		return fmt.Errorf("api: shutdown: %w", err)
	}
	return nil
}

// listenUnix prepares the socket path and listens on it with the given mode.
func listenUnix(path string, mode os.FileMode) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("api: create socket directory for %s: %w", path, err)
	}
	if err := removeStale(path); err != nil {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("api: listen on %s: %w", path, err)
	}
	if err := os.Chmod(path, mode); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("api: chmod %s: %w", path, err)
	}
	return ln, nil
}

// removeStale deletes a leftover socket file nobody listens on. It refuses to
// touch anything that is not a socket, and fails when a daemon is live.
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
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("api: remove stale socket %s: %w", path, err)
	}
	return nil
}

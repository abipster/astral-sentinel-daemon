package prometheus

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

// contentType is the Prometheus text format, version 0.0.4.
const contentType = "text/plain; version=0.0.4; charset=utf-8"

// Handler returns the HTTP handler: /metrics for GET and HEAD only.
func (o *Output) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// Render from a copy, then write: a slow client holds no lock.
		body := render(o.current())
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(body)
	})
}

// Start binds the listen address and serves in the background. A bind error
// is returned, so the host marks the output failed.
func (o *Output) Start(context.Context) error {
	o.srvMu.Lock()
	defer o.srvMu.Unlock()
	if o.closed {
		return errors.New("prometheus: already closed")
	}
	if o.srv != nil {
		return nil
	}
	ln, err := net.Listen("tcp", o.addr)
	if err != nil {
		return fmt.Errorf("prometheus: cannot listen: %w", err)
	}
	srv := &http.Server{
		Handler:           o.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      10 * time.Second,
	}
	o.ln, o.srv = ln, srv
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			o.srvMu.Lock()
			o.serveEr = err
			o.srvMu.Unlock()
		}
	}()
	return nil
}

// Addr returns the address the output listens on, or "" before Start.
func (o *Output) Addr() string {
	o.srvMu.Lock()
	defer o.srvMu.Unlock()
	if o.ln == nil {
		return ""
	}
	return o.ln.Addr().String()
}

// Health returns nil while the output is listening.
func (o *Output) Health() error {
	o.srvMu.Lock()
	defer o.srvMu.Unlock()
	switch {
	case o.serveEr != nil:
		return fmt.Errorf("prometheus: server stopped: %w", o.serveEr)
	case o.srv == nil || o.closed:
		return errors.New("prometheus: not listening")
	}
	return nil
}

// Close stops the server, waiting up to 2 s for open scrapes. It is safe to
// call more than once.
func (o *Output) Close() error {
	o.srvMu.Lock()
	srv := o.srv
	already := o.closed
	o.closed = true
	o.srvMu.Unlock()
	if srv == nil || already {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
	}
	return nil
}

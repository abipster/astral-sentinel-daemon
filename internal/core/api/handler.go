package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"time"
)

// maxCancelBody caps how much of a cancel request body the server drains.
const maxCancelBody = 1 << 10

// Handler returns the HTTP handler, for tests with httptest.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			writeError(w, http.StatusInternalServerError, "internal", "internal error")
		}
	}()
	switch r.URL.Path {
	case "/v1/status":
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		s.handleStatus(w)
	case "/v1/cancel":
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		s.handleCancel(w, r)
	default:
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	}
}

type levelJSON struct {
	Number int    `json:"number"`
	Name   string `json:"name"`
}

type countdownJSON struct {
	RemainingSeconds float64 `json:"remaining_seconds"`
	TotalSeconds     float64 `json:"total_seconds"`
	HardTrip         bool    `json:"hard_trip"`
	Armed            bool    `json:"armed"`
	Rule             string  `json:"rule"`
}

type sourceJSON struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Reason string `json:"reason"`
}

type statusJSON struct {
	At        time.Time          `json:"at"`
	Level     levelJSON          `json:"level"`
	Mode      string             `json:"mode"`
	Latched   bool               `json:"latched"`
	Countdown *countdownJSON     `json:"countdown"`
	Sources   []sourceJSON       `json:"sources"`
	Values    map[string]float64 `json:"values"`
}

func (s *Server) handleStatus(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, s.statusBody(s.provider.Status()))
}

func (s *Server) statusBody(st Status) statusJSON {
	body := statusJSON{
		At:      st.At,
		Level:   levelJSON{Number: st.Level, Name: st.LevelName},
		Mode:    st.Mode,
		Latched: st.Latched,
		Sources: make([]sourceJSON, 0, len(st.Sources)),
		Values:  make(map[string]float64, len(st.Values)),
	}
	if c := st.Countdown; c != nil {
		remaining := c.Deadline.Sub(s.opt.Now())
		body.Countdown = &countdownJSON{
			RemainingSeconds: max(remaining, 0).Seconds(),
			TotalSeconds:     c.Total.Seconds(),
			HardTrip:         c.HardTrip,
			Armed:            c.Armed,
			Rule:             c.Rule,
		}
	}
	for _, src := range st.Sources {
		body.Sources = append(body.Sources, sourceJSON(src))
	}
	for name, v := range st.Values {
		// JSON cannot hold NaN or Inf; an unusable value counts as unknown.
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			body.Values[name] = v
		}
	}
	return body
}

type cancelJSON struct {
	Result  CancelResult `json:"result"`
	Message string       `json:"message,omitempty"`
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	// The body is ignored and never read here, so a client that stalls
	// mid-body cannot delay the cancel; the server caps what it drains.
	r.Body = http.MaxBytesReader(w, r.Body, maxCancelBody)

	// Only one canceler call runs at a time: a canceler that ignores its
	// context cannot pile up goroutines through repeated requests.
	select {
	case s.cancelSlot <- struct{}{}:
	default:
		writeError(w, http.StatusServiceUnavailable, "cancel_busy", "a cancel request is already running")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.opt.CancelTimeout)
	defer cancel()

	type outcome struct {
		res CancelResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		defer func() { <-s.cancelSlot }()
		defer func() {
			if rec := recover(); rec != nil {
				done <- outcome{err: errors.New("canceler panicked")}
			}
		}()
		res, err := s.canceler.CancelPoweroff(ctx, "api")
		done <- outcome{res, err}
	}()

	select {
	case <-ctx.Done():
		writeCancelTimeout(w)
	case out := <-done:
		switch {
		case out.err != nil && ctx.Err() != nil:
			writeCancelTimeout(w)
		case out.err != nil:
			writeError(w, http.StatusInternalServerError, "cancel_failed", "cancel failed")
		case out.res == NoCountdown:
			writeJSON(w, http.StatusOK, cancelJSON{Result: NoCountdown, Message: "no power-off countdown is running"})
		default:
			writeJSON(w, http.StatusOK, cancelJSON{Result: Cancelled})
		}
	}
}

func writeCancelTimeout(w http.ResponseWriter) {
	writeError(w, http.StatusServiceUnavailable, "cancel_timeout", "cancel timed out")
}

type errorJSON struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, errorJSON{errorBody{Code: code, Message: msg}})
}

// writeJSON encodes v first, so an encoding failure becomes a clean 500.
func writeJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		status = http.StatusInternalServerError
		buf.Reset()
		buf.WriteString(`{"error":{"code":"internal","message":"internal error"}}` + "\n")
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

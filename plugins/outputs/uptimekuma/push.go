package uptimekuma

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// maxBody bounds how much of a response is read and discarded.
const maxBody = 4096

// push is one push waiting for the worker.
type push struct {
	status string
	msg    string
}

// enqueue queues p without blocking. It reports false when the queue is full.
// The caller holds o.mu.
func (o *Output) enqueue(p push) bool {
	select {
	case o.queue <- p:
		return true
	default:
		return false
	}
}

// queuePush queues an alert or a state change, and counts it when the queue
// is full. The caller holds o.mu.
func (o *Output) queuePush(p push) {
	if !o.enqueue(p) {
		o.dropped++
	}
}

// deliver sends one push and records the result for Health. A push cut short
// by Close is not a failure, so it is not recorded.
func (o *Output) deliver(ctx context.Context, p push) {
	err := o.send(ctx, p)
	if ctx.Err() != nil {
		return
	}
	o.mu.Lock()
	o.pushErr = err
	o.mu.Unlock()
}

// send pushes p with the retries of the options. Network errors, 5xx and 429
// are retried with a backoff of 1 s, then 2 s. Other 4xx answers are not.
// A push that fails for good is logged once, with its status code and attempt
// count, and never with the URL.
func (o *Output) send(ctx context.Context, p push) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	u := buildURL(o.base, p.status, p.msg)
	attempts := 0
	var code int
	var err error
	for {
		attempts++
		var retry bool
		code, retry, err = o.attempt(ctx, u)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil || !retry || attempts > o.cfg.retries {
			break
		}
		if !sleep(ctx, o.cfg.backoff<<(attempts-1)) {
			return ctx.Err()
		}
	}
	if err != nil {
		o.log.Warn("uptime_kuma push failed", "status", p.status, "http_status", code, "attempts", attempts, "error", err.Error())
	}
	return err
}

// attempt makes one GET request bounded by the timeout. It returns the HTTP
// status (0 without an answer), whether the failure is worth a retry, and the
// error. The error never holds the URL.
func (o *Output) attempt(ctx context.Context, u string) (int, bool, error) {
	actx, cancel := context.WithTimeout(ctx, o.cfg.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodGet, u, nil)
	if err != nil {
		return 0, false, errors.New("cannot build the push request")
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return 0, true, unwrapURLError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
	switch {
	case resp.StatusCode/100 == 2:
		return resp.StatusCode, false, nil
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
		return resp.StatusCode, true, fmt.Errorf("HTTP %d", resp.StatusCode)
	default:
		return resp.StatusCode, false, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
}

// unwrapURLError returns the error inside a *url.Error, which repeats the URL
// and so the token.
func unwrapURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// buildURL returns the push URL with status and msg set. Any ping parameter
// is removed, and msg is capped at maxMsg characters.
func buildURL(base *url.URL, status, msg string) string {
	u := *base
	q := u.Query()
	q.Del("ping")
	q.Set("status", status)
	q.Set("msg", truncate(msg, maxMsg))
	u.RawQuery = q.Encode()
	return u.String()
}

// sleep waits for d or until ctx is done. It reports whether the wait ended
// normally.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

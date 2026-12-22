package registry

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

// defaultIdleTimeout is deliberately generous: an inspecting corporate proxy may
// hold a large layer for a while before forwarding its first byte.
const defaultIdleTimeout = 5 * time.Minute

// idleTimeoutTransport aborts a request once no data has arrived for timeout,
// while waiting for the headers or between two body reads. A slow but steady
// download is never cut, unlike with an overall deadline.
type idleTimeoutTransport struct {
	base    http.RoundTripper
	timeout time.Duration
}

func (t *idleTimeoutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(req.Context())
	stalled := fmt.Errorf("no data received from %s for %s", req.URL.Host, t.timeout)
	timer := time.AfterFunc(t.timeout, func() { cancel(stalled) })
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	timer.Stop()
	if err != nil {
		err = stallCause(ctx, stalled, err)
		cancel(nil)
		return nil, err
	}
	resp.Body = &idleTimeoutBody{
		body: resp.Body, ctx: ctx, cancel: cancel, stalled: stalled, timer: timer, timeout: t.timeout,
	}
	return resp, nil
}

// stallCause replaces the generic "context canceled" with the stall error when
// the idle timer is what cancelled the request.
func stallCause(ctx context.Context, stalled, err error) error {
	if context.Cause(ctx) == stalled { //nolint:errorlint // identity check on our own sentinel
		return stalled
	}
	return err
}

// idleTimeoutBody runs the idle timer only while a Read is blocked, so time the
// consumer spends writing to disk does not count as a stall.
type idleTimeoutBody struct {
	body    io.ReadCloser
	ctx     context.Context
	cancel  context.CancelCauseFunc
	stalled error
	timer   *time.Timer
	timeout time.Duration
}

func (b *idleTimeoutBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.timeout)
	n, err := b.body.Read(p)
	b.timer.Stop()
	if err != nil && err != io.EOF { //nolint:errorlint // io.Reader returns a bare io.EOF
		err = stallCause(b.ctx, b.stalled, err)
	}
	return n, err
}

func (b *idleTimeoutBody) Close() error {
	b.timer.Stop()
	err := b.body.Close()
	b.cancel(nil)
	return err
}

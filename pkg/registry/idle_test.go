package registry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func idleGet(t *testing.T, timeout time.Duration, handler http.HandlerFunc) ([]byte, error) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := &http.Client{Transport: &idleTimeoutTransport{base: http.DefaultTransport, timeout: timeout}}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	return io.ReadAll(resp.Body)
}

func TestIdleTimeout_StalledHeaders(t *testing.T) {
	_, err := idleGet(t, 50*time.Millisecond, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	assert.ErrorContains(t, err, "no data received")
}

func TestIdleTimeout_StalledBody(t *testing.T) {
	_, err := idleGet(t, 50*time.Millisecond, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("x"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	require.ErrorContains(t, err, "no data received")
	assert.NotErrorIs(t, err, context.Canceled, "a stall must stay retryable")
}

func TestIdleTimeout_SlowButSteadyBodyCompletes(t *testing.T) {
	// The whole transfer takes longer than the timeout; no single gap does.
	body, err := idleGet(t, 400*time.Millisecond, func(w http.ResponseWriter, _ *http.Request) {
		for range 12 {
			_, _ = w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond)
		}
	})
	require.NoError(t, err)
	assert.Len(t, body, 12)
}

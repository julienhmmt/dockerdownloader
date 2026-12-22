package pipeline

import (
	"context"
	"errors"
	"fmt"
	"net"
	"syscall"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/stretchr/testify/assert"

	"github.com/julienhmmt/dockerdownloader/pkg/registry"
)

func TestImageFailure_Reason(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{nil, ""},
		{context.Canceled, "cancelled"},
		{fmt.Errorf("%w: image is linux/amd64", registry.ErrPlatformMismatch), "not published for the requested platform"},
		{&transport.Error{StatusCode: 401}, "image not found, or private (see registry_auth)"},
		{&transport.Error{StatusCode: 404}, "image or tag not found"},
		{&transport.Error{StatusCode: 429}, "registry rate limit reached, retry later"},
		{&transport.Error{StatusCode: 503}, "registry error (HTTP 503), retry later"},
		{&transport.Error{StatusCode: 400}, "refused by the registry (HTTP 400)"},
		{&net.DNSError{Name: "nope.example"}, "host not found: nope.example"},
		{&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, "connection refused by the registry or the proxy"},
		{context.DeadlineExceeded, "the registry did not answer in time"},
		{syscall.ENOSPC, "disk full in the work dir"},
		{errors.New("odd\nerror"), "odd error"},
	}
	for _, c := range cases {
		err := c.err
		if err != nil {
			err = fmt.Errorf("pull x: %w", err)
		}
		got := ImageFailure{Err: err}.Reason()
		if c.want == "odd error" {
			got = got[len("pull x: "):]
		}
		assert.Equal(t, c.want, got)
	}
}

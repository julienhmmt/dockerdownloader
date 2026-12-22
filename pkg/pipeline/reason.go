package pipeline

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"syscall"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/julienhmmt/dockerdownloader/pkg/registry"
)

// Reason explains in a few plain words why the image could not be downloaded,
// and what to do about it when there is something to do. Err keeps the full
// technical message.
func (f ImageFailure) Reason() string {
	if f.Err == nil {
		return ""
	}
	var (
		regErr *transport.Error
		dnsErr *net.DNSError
		netErr net.Error
	)
	switch {
	case errors.Is(f.Err, context.Canceled):
		return "cancelled"
	case errors.Is(f.Err, registry.ErrPlatformMismatch):
		return "not published for the requested platform"
	case errors.Is(f.Err, syscall.ENOSPC):
		return "disk full in the work dir"
	case errors.As(f.Err, &regErr):
		return registryReason(regErr.StatusCode)
	case errors.As(f.Err, &dnsErr):
		return "host not found: " + dnsErr.Name
	case errors.Is(f.Err, syscall.ECONNREFUSED):
		return "connection refused by the registry or the proxy"
	case errors.As(f.Err, &netErr) && netErr.Timeout():
		return "the registry did not answer in time"
	}
	return strings.ReplaceAll(f.Err.Error(), "\n", " ")
}

// registryReason explains an HTTP error status returned by a registry.
func registryReason(code int) string {
	switch {
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		// Registries answer the same for a private and for a missing repository.
		return "image not found, or private (see registry_auth)"
	case code == http.StatusNotFound:
		return "image or tag not found"
	case code == http.StatusTooManyRequests:
		return "registry rate limit reached, retry later"
	case code >= 500:
		return fmt.Sprintf("registry error (HTTP %d), retry later", code)
	}
	return fmt.Sprintf("refused by the registry (HTTP %d)", code)
}

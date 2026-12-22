package registry_test

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/crane"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/julienhmmt/dockerdownloader/pkg/log"
	"github.com/julienhmmt/dockerdownloader/pkg/registry"
)

func TestSave_ChecksSingleArchPlatform(t *testing.T) {
	host := startRegistry(t, &atomic.Bool{})
	img, err := random.Image(1024, 1)
	require.NoError(t, err)
	img, err = mutate.ConfigFile(img, &v1.ConfigFile{OS: "linux", Architecture: "arm64", Variant: "v8", RootFS: v1.RootFS{Type: "layers"}})
	require.NoError(t, err)
	require.NoError(t, crane.Push(img, host+"/test/app:1"))

	for platform, ok := range map[string]bool{
		"linux/arm64": true, "linux/arm64/v8": true, "linux/amd64": false, "windows/arm64": false, "linux/arm64/v9": false,
	} {
		t.Run(platform, func(t *testing.T) {
			p := registry.NewPuller(platform, "", false, log.Discard())
			_, err := p.Save(context.Background(), host+"/test/app:1", "r.local/app:1", filepath.Join(t.TempDir(), "a.tar"), nil)
			if ok {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, registry.ErrPlatformMismatch)
			assert.ErrorContains(t, err, "linux/arm64")
		})
	}
}

func TestDigest_MatchesSavedDigest(t *testing.T) {
	host := startRegistry(t, &atomic.Bool{})
	img, err := random.Image(1024, 1)
	require.NoError(t, err)
	require.NoError(t, crane.Push(img, host+"/test/app:1"))
	p := registry.NewPuller("", "", false, log.Discard())
	saved, err := p.Save(context.Background(), host+"/test/app:1", "r.local/app:1", filepath.Join(t.TempDir(), "a.tar"), nil)
	require.NoError(t, err)
	got, err := p.Digest(context.Background(), host+"/test/app:1")
	require.NoError(t, err)
	assert.Equal(t, saved, got)
}

func TestValidatePlatform(t *testing.T) {
	for platform, ok := range map[string]bool{
		"": true, "linux/amd64": true, "linux/arm/v7": true, "linux": false, "/amd64": false, "a/b/c/d": false,
	} {
		assert.Equal(t, ok, registry.ValidatePlatform(platform) == nil, "%q", platform)
	}
}

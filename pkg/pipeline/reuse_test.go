package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/julienhmmt/dockerdownloader/pkg/registry"
)

func TestDownload_SecondPassReusesImagesOfThisRun(t *testing.T) {
	saver := &fakeSaver{}
	pl := newTestPipeline(saver, 1)
	session := Session{WorkDir: t.TempDir(), TempWorkDir: true}
	refs := []string{"repo/a:1", "repo/b:1"}

	first, _, err := pl.Download(context.Background(), session, refs, nil, nil)
	require.NoError(t, err)
	require.NoError(t, os.Remove(first[1].TarPath)) // purged in between

	second, failures, err := pl.Download(context.Background(), session, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	assert.Equal(t, first, second)
	assert.Equal(t, 1, saver.attemptCount("docker.io/repo/a:1"), "kept without -resume")
	assert.Equal(t, 2, saver.attemptCount("docker.io/repo/b:1"), "a purged tarball is pulled again")
}

func TestDownload_PlatformMismatchIsNotRetried(t *testing.T) {
	ref := "docker.io/repo/a:1"
	saver := &fakeSaver{failRefs: map[string]bool{ref: true}, failErr: registry.ErrPlatformMismatch}
	_, failures, err := newTestPipeline(saver, 1).Download(context.Background(), Session{WorkDir: t.TempDir()}, []string{"repo/a:1"}, nil, nil)
	require.NoError(t, err)
	assert.Len(t, failures, 1)
	assert.Equal(t, 1, saver.attemptCount(ref))
}

// resolvingSaver also reports the digest a tag currently points to.
type resolvingSaver struct {
	fakeSaver
	digest string
	err    error
}

func (r *resolvingSaver) Digest(context.Context, string) (string, error) { return r.digest, r.err }

func TestDownload_ResumeChecksMovingTags(t *testing.T) {
	const pinned = "repo/app@" + cachedDigest
	for _, tc := range []struct {
		name, ref, current string
		err                error
		pulls              int
	}{
		{"unchanged tag is reused", "repo/app:latest", cachedDigest, nil, 0},
		{"moved tag is pulled again", "repo/app:latest", "sha256:other", nil, 1},
		{"offline keeps the cache", "repo/app:latest", "", errors.New("no network"), 0},
		{"pinned digest is never checked", pinned, "sha256:other", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saver := &resolvingSaver{digest: tc.current, err: tc.err}
			pl := newTestPipeline(saver, 1)
			pl.cfg.Resume = true
			workDir := t.TempDir()
			tarPath := filepath.Join(workDir, "images", tarballName(tc.ref))
			require.NoError(t, os.MkdirAll(filepath.Dir(tarPath), 0o755))
			writeMinimalTar(t, tarPath)
			writeResumeSidecarsForTest(t, tarPath, cachedDigest, resumeMetaFor(pl, tc.ref))

			_, failures, err := pl.Download(context.Background(), Session{WorkDir: workDir}, []string{tc.ref}, nil, nil)
			require.NoError(t, err)
			assert.Empty(t, failures)
			total := 0
			for _, n := range saver.attempts {
				total += n
			}
			assert.Equal(t, tc.pulls, total)
		})
	}
}

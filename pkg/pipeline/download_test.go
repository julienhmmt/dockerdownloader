package pipeline

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/julienhmmt/dockerdownloader/pkg/bundle"
	"github.com/julienhmmt/dockerdownloader/pkg/config"
	"github.com/julienhmmt/dockerdownloader/pkg/imagelist"
	"github.com/julienhmmt/dockerdownloader/pkg/log"
	"github.com/julienhmmt/dockerdownloader/pkg/registry"
)

// fakeSaver records calls and optionally fails for refs in failRefs. It tracks
// the peak number of concurrent Save calls so tests can assert on parallelism.
// failUntil maps a ref to the number of times it should fail before succeeding,
// modelling transient errors that recover on retry.
type fakeSaver struct {
	failRefs  map[string]bool
	failUntil map[string]int
	// failErr, when set, is the wrapped cause returned for refs in failRefs.
	failErr error
	delay   time.Duration

	mu       sync.Mutex
	inFlight int
	peak     int
	attempts map[string]int
}

func (f *fakeSaver) Save(_ context.Context, srcRef, _, destPath string, _ registry.BytesFunc) (string, error) {
	f.mu.Lock()
	f.inFlight++
	if f.inFlight > f.peak {
		f.peak = f.inFlight
	}
	if f.attempts == nil {
		f.attempts = map[string]int{}
	}
	f.attempts[srcRef]++
	attempt := f.attempts[srcRef]
	f.mu.Unlock()

	if f.delay > 0 {
		time.Sleep(f.delay)
	}

	f.mu.Lock()
	f.inFlight--
	f.mu.Unlock()

	if f.failRefs[srcRef] {
		if f.failErr != nil {
			return "", fmt.Errorf("pull %s: %w", srcRef, f.failErr)
		}
		return "", fmt.Errorf("boom: %s", srcRef)
	}
	if n, ok := f.failUntil[srcRef]; ok && attempt <= n {
		return "", fmt.Errorf("transient %d: %s", attempt, srcRef)
	}
	// Write a small file so resume content-hash sidecars can stream-hash it.
	if destPath != "" {
		if err := os.WriteFile(destPath, []byte("fake-tar-"+srcRef), 0o644); err != nil {
			return "", err
		}
	}
	return "sha256:fake", nil
}

func (f *fakeSaver) attemptCount(ref string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attempts[ref]
}

// cachedDigest is a well-formed digest recorded by a prior run's sidecar.
const cachedDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

func newTestPipeline(saver imageSaver, concurrency int) *Pipeline {
	return &Pipeline{
		cfg:            config.Config{RegistryPrefix: "rgy.local", Concurrency: concurrency, Retries: 2},
		puller:         saver,
		logger:         log.Discard(),
		retryBaseDelay: time.Millisecond,
	}
}

func TestDownload_PreservesInputOrder(t *testing.T) {
	refs := []string{"a/x:1", "b/y:2", "c/z:3", "d/w:4"}
	saver := &fakeSaver{delay: 2 * time.Millisecond}
	pl := newTestPipeline(saver, 4)

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: t.TempDir()}, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	require.Len(t, entries, len(refs))
	for i, ref := range refs {
		assert.Equal(t, ref, entries[i].SourceRef, "entry %d out of order", i)
	}
}

func TestDownload_PartitionsFailures(t *testing.T) {
	refs := []string{"ok/one:1", "bad/two:2", "ok/three:3"}
	// Save sees the normalized pull ref; Docker Hub shorthand gains a host.
	saver := &fakeSaver{failRefs: map[string]bool{"docker.io/bad/two:2": true}}
	pl := newTestPipeline(saver, 2)

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: t.TempDir()}, refs, nil, nil)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	require.Len(t, failures, 1)
	assert.Equal(t, "ok/one:1", entries[0].SourceRef)
	assert.Equal(t, "ok/three:3", entries[1].SourceRef)
	assert.Equal(t, "bad/two:2", failures[0].Ref)
	assert.Error(t, failures[0].Err)
}

func TestDownload_RespectsConcurrencyLimit(t *testing.T) {
	refs := make([]string, 12)
	for i := range refs {
		refs[i] = fmt.Sprintf("repo/img:%d", i)
	}
	saver := &fakeSaver{delay: 10 * time.Millisecond}
	pl := newTestPipeline(saver, 3)

	_, _, err := pl.Download(context.Background(), Session{WorkDir: t.TempDir()}, refs, nil, nil)
	require.NoError(t, err)
	assert.LessOrEqual(t, saver.peak, 3, "exceeded concurrency limit")
	assert.Greater(t, saver.peak, 1, "did not run in parallel")
}

func TestDownload_ReportsProgressOncePerImage(t *testing.T) {
	refs := []string{"a:1", "b:2", "c:3"}
	saver := &fakeSaver{}
	pl := newTestPipeline(saver, 4)

	var calls int32
	maxCurrent := int32(0)
	_, _, err := pl.Download(context.Background(), Session{WorkDir: t.TempDir()}, refs,
		func(current, total int, _ string, _ error) {
			atomic.AddInt32(&calls, 1)
			if int32(current) > atomic.LoadInt32(&maxCurrent) {
				atomic.StoreInt32(&maxCurrent, int32(current))
			}
			assert.Equal(t, len(refs), total)
		}, nil)
	require.NoError(t, err)
	assert.Equal(t, int32(len(refs)), calls)
	assert.Equal(t, int32(len(refs)), maxCurrent)
}

// writeResumeSidecarsForTest writes .digest, .meta, and a matching .sha256 for
// path, as a prior successful run would.
func writeResumeSidecarsForTest(t *testing.T, tarPath, regDigest string, meta resumeMeta) {
	t.Helper()
	require.NoError(t, os.WriteFile(tarPath+".digest", []byte(regDigest), 0o644))
	data, err := json.Marshal(meta)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(tarPath+".meta", data, 0o644))
	sum, err := fileSHA256(tarPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(tarPath+".sha256", []byte(sum), 0o644))
}

// resumeMetaFor returns the provenance a successful pull of ref would record
// under pl's current destination prefix and platform.
func resumeMetaFor(pl *Pipeline, ref string) resumeMeta {
	return resumeMeta{
		SourceRef: ref,
		DestRef:   imagelist.Retag(ref, pl.cfg.RegistryPrefix),
		Platform:  pl.cfg.Platform,
	}
}

func TestDownload_ResumeReusesExistingTarball(t *testing.T) {
	refs := []string{"repo/cached:1", "repo/fresh:2"}
	saver := &fakeSaver{}
	pl := newTestPipeline(saver, 2)
	pl.cfg.Resume = true
	workDir := t.TempDir()

	// Pre-seed a valid tarball + digest + meta + content-hash sidecars for the
	// first ref, as a prior successful run would.
	imagesDir := filepath.Join(workDir, "images")
	require.NoError(t, os.MkdirAll(imagesDir, 0o755))
	cachedTar := filepath.Join(imagesDir, tarballName("repo/cached:1"))
	writeMinimalTar(t, cachedTar)
	writeResumeSidecarsForTest(t, cachedTar, cachedDigest, resumeMetaFor(pl, "repo/cached:1"))

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: workDir}, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	require.Len(t, entries, 2)
	// The cached ref is reused (no Save call) and keeps its recorded digest.
	assert.Equal(t, 0, saver.attemptCount("docker.io/repo/cached:1"))
	assert.Equal(t, cachedDigest, entries[0].Digest)
	// The fresh ref is pulled normally.
	assert.Equal(t, 1, saver.attemptCount("docker.io/repo/fresh:2"))
}

func TestDownload_ResumeReusesWhenSettingsMatch(t *testing.T) {
	refs := []string{"repo/cached:1"}
	saver := &fakeSaver{}
	pl := newTestPipeline(saver, 1)
	pl.cfg.Resume = true
	pl.cfg.Platform = "linux/arm64"
	workDir := t.TempDir()
	imagesDir := filepath.Join(workDir, "images")
	require.NoError(t, os.MkdirAll(imagesDir, 0o755))
	cachedTar := filepath.Join(imagesDir, tarballName("repo/cached:1"))
	writeMinimalTar(t, cachedTar)
	writeResumeSidecarsForTest(t, cachedTar, cachedDigest, resumeMetaFor(pl, "repo/cached:1"))

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: workDir}, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	require.Len(t, entries, 1)
	assert.Equal(t, 0, saver.attemptCount("docker.io/repo/cached:1"), "matching settings must reuse")
	assert.Equal(t, cachedDigest, entries[0].Digest)
}

func TestDownload_ResumeRejectsTarballBuiltForAnotherDestRef(t *testing.T) {
	refs := []string{"repo/cached:1"}
	saver := &fakeSaver{}
	pl := newTestPipeline(saver, 1)
	pl.cfg.Resume = true
	workDir := t.TempDir()
	imagesDir := filepath.Join(workDir, "images")
	require.NoError(t, os.MkdirAll(imagesDir, 0o755))
	cachedTar := filepath.Join(imagesDir, tarballName("repo/cached:1"))
	writeMinimalTar(t, cachedTar)
	// Recorded for a different registry prefix than the current run uses.
	stale := resumeMetaFor(pl, "repo/cached:1")
	stale.DestRef = "rgy.other/docker.io/repo/cached:1"
	writeResumeSidecarsForTest(t, cachedTar, cachedDigest, stale)

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: workDir}, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	require.Len(t, entries, 1)
	assert.Equal(t, 1, saver.attemptCount("docker.io/repo/cached:1"), "dest ref change must re-pull")
	assert.Equal(t, "sha256:fake", entries[0].Digest)
	assert.Equal(t, imagelist.Retag("repo/cached:1", "rgy.local"), entries[0].DestRef)
}

func TestDownload_ResumeRejectsTarballBuiltForAnotherPlatform(t *testing.T) {
	refs := []string{"repo/cached:1"}
	saver := &fakeSaver{}
	pl := newTestPipeline(saver, 1)
	pl.cfg.Resume = true
	pl.cfg.Platform = "linux/arm64"
	workDir := t.TempDir()
	imagesDir := filepath.Join(workDir, "images")
	require.NoError(t, os.MkdirAll(imagesDir, 0o755))
	cachedTar := filepath.Join(imagesDir, tarballName("repo/cached:1"))
	writeMinimalTar(t, cachedTar)
	stale := resumeMetaFor(pl, "repo/cached:1")
	stale.Platform = "linux/amd64"
	writeResumeSidecarsForTest(t, cachedTar, cachedDigest, stale)

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: workDir}, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	require.Len(t, entries, 1)
	assert.Equal(t, 1, saver.attemptCount("docker.io/repo/cached:1"), "platform change must re-pull")
	assert.Equal(t, "sha256:fake", entries[0].Digest)
}

func TestDownload_ResumeRejectsTarballWithoutMetaSidecar(t *testing.T) {
	refs := []string{"repo/cached:1"}
	saver := &fakeSaver{}
	pl := newTestPipeline(saver, 1)
	pl.cfg.Resume = true
	workDir := t.TempDir()
	imagesDir := filepath.Join(workDir, "images")
	require.NoError(t, os.MkdirAll(imagesDir, 0o755))
	cachedTar := filepath.Join(imagesDir, tarballName("repo/cached:1"))
	writeMinimalTar(t, cachedTar)
	// A legacy work dir: digest + content hash, but no meta sidecar.
	require.NoError(t, os.WriteFile(cachedTar+".digest", []byte(cachedDigest), 0o644))
	sum, err := fileSHA256(cachedTar)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(cachedTar+".sha256", []byte(sum), 0o644))

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: workDir}, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	require.Len(t, entries, 1)
	assert.Equal(t, 1, saver.attemptCount("docker.io/repo/cached:1"), "legacy cache without meta must re-pull")
	assert.Equal(t, "sha256:fake", entries[0].Digest)
}

func TestDownload_ResumeRejectsTruncatedTarball(t *testing.T) {
	refs := []string{"repo/cached:1", "repo/fresh:2"}
	saver := &fakeSaver{}
	pl := newTestPipeline(saver, 2)
	pl.cfg.Resume = true
	workDir := t.TempDir()

	// Seed a truncated tarball with both sidecars: tarballComplete fails.
	imagesDir := filepath.Join(workDir, "images")
	require.NoError(t, os.MkdirAll(imagesDir, 0o755))
	cachedTar := filepath.Join(imagesDir, tarballName("repo/cached:1"))
	require.NoError(t, os.WriteFile(cachedTar, []byte("not-a-complete-tar"), 0o644))
	writeResumeSidecarsForTest(t, cachedTar, cachedDigest, resumeMetaFor(pl, "repo/cached:1"))

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: workDir}, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	require.Len(t, entries, 2)
	// The truncated ref is re-pulled rather than reused.
	assert.Equal(t, 1, saver.attemptCount("docker.io/repo/cached:1"))
	assert.Equal(t, "sha256:fake", entries[0].Digest)
	assert.Equal(t, 1, saver.attemptCount("docker.io/repo/fresh:2"))
}

func TestDownload_ResumeRejectsMissingSidecar(t *testing.T) {
	refs := []string{"repo/cached:1", "repo/fresh:2"}
	saver := &fakeSaver{}
	pl := newTestPipeline(saver, 2)
	pl.cfg.Resume = true
	workDir := t.TempDir()

	// Seed a complete valid tarball but NO digest sidecar: re-pull.
	imagesDir := filepath.Join(workDir, "images")
	require.NoError(t, os.MkdirAll(imagesDir, 0o755))
	cachedTar := filepath.Join(imagesDir, tarballName("repo/cached:1"))
	writeMinimalTar(t, cachedTar)

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: workDir}, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	require.Len(t, entries, 2)
	assert.Equal(t, 1, saver.attemptCount("docker.io/repo/cached:1"))
	assert.Equal(t, "sha256:fake", entries[0].Digest)
}

func TestDownload_ResumeRejectsMissingContentHash(t *testing.T) {
	// Old work dirs only had .digest; fail closed and re-pull without .sha256.
	refs := []string{"repo/cached:1"}
	saver := &fakeSaver{}
	pl := newTestPipeline(saver, 1)
	pl.cfg.Resume = true
	workDir := t.TempDir()
	imagesDir := filepath.Join(workDir, "images")
	require.NoError(t, os.MkdirAll(imagesDir, 0o755))
	cachedTar := filepath.Join(imagesDir, tarballName("repo/cached:1"))
	writeMinimalTar(t, cachedTar)
	require.NoError(t, os.WriteFile(cachedTar+".digest", []byte(cachedDigest), 0o644))

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: workDir}, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	require.Len(t, entries, 1)
	assert.Equal(t, 1, saver.attemptCount("docker.io/repo/cached:1"))
	assert.Equal(t, "sha256:fake", entries[0].Digest)
}

func TestDownload_ResumeRejectsContentHashMismatch(t *testing.T) {
	refs := []string{"repo/cached:1"}
	saver := &fakeSaver{}
	pl := newTestPipeline(saver, 1)
	pl.cfg.Resume = true
	workDir := t.TempDir()
	imagesDir := filepath.Join(workDir, "images")
	require.NoError(t, os.MkdirAll(imagesDir, 0o755))
	cachedTar := filepath.Join(imagesDir, tarballName("repo/cached:1"))
	writeMinimalTar(t, cachedTar)
	require.NoError(t, os.WriteFile(cachedTar+".digest", []byte(cachedDigest), 0o644))
	require.NoError(t, os.WriteFile(cachedTar+".sha256", []byte("deadbeef"), 0o644))

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: workDir}, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	require.Len(t, entries, 1)
	assert.Equal(t, 1, saver.attemptCount("docker.io/repo/cached:1"))
}

func TestDownload_ResumeRejectsTamperedTarWithStaleContentHash(t *testing.T) {
	refs := []string{"repo/cached:1"}
	saver := &fakeSaver{}
	pl := newTestPipeline(saver, 1)
	pl.cfg.Resume = true
	workDir := t.TempDir()
	imagesDir := filepath.Join(workDir, "images")
	require.NoError(t, os.MkdirAll(imagesDir, 0o755))
	cachedTar := filepath.Join(imagesDir, tarballName("repo/cached:1"))
	writeMinimalTar(t, cachedTar)
	writeResumeSidecarsForTest(t, cachedTar, cachedDigest, resumeMetaFor(pl, "repo/cached:1"))
	// Tamper bytes but leave the old content hash (attacker scenario).
	data, err := os.ReadFile(cachedTar)
	require.NoError(t, err)
	data[0] ^= 0xff
	require.NoError(t, os.WriteFile(cachedTar, data, 0o644))

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: workDir}, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	require.Len(t, entries, 1)
	assert.Equal(t, 1, saver.attemptCount("docker.io/repo/cached:1"))
}

// TestDownload_WritesSidecarsOnSuccessOnly locks in the resume sidecar
// contract: a successful pull records .digest, .sha256, and .meta beside the
// tarball, while a failed pull writes none of them.
func TestDownload_WritesSidecarsOnSuccessOnly(t *testing.T) {
	refs := []string{"ok/one:1", "bad/two:2"}
	saver := &fakeSaver{failRefs: map[string]bool{"docker.io/bad/two:2": true}}
	pl := newTestPipeline(saver, 2)
	workDir := t.TempDir()

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: workDir}, refs, nil, nil)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Len(t, failures, 1)

	for _, suffix := range []string{".digest", ".sha256", ".meta"} {
		_, statErr := os.Stat(entries[0].TarPath + suffix)
		require.NoError(t, statErr, "successful pull must write %s", suffix)
	}
	failTar := filepath.Join(workDir, "images", tarballName("bad/two:2"))
	for _, suffix := range []string{".digest", ".sha256", ".meta"} {
		_, statErr := os.Stat(failTar + suffix)
		assert.True(t, os.IsNotExist(statErr), "failed pull must not write %s", suffix)
	}
}

func TestDownload_WritesContentHashSidecar(t *testing.T) {
	refs := []string{"repo/a:1"}
	saver := &fakeSaver{}
	pl := newTestPipeline(saver, 1)
	workDir := t.TempDir()
	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: workDir}, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	require.Len(t, entries, 1)
	tarPath := entries[0].TarPath
	_, err = os.Stat(tarPath + ".digest")
	require.NoError(t, err)
	sumBytes, err := os.ReadFile(tarPath + ".sha256")
	require.NoError(t, err)
	got, err := fileSHA256(tarPath)
	require.NoError(t, err)
	assert.Equal(t, got, strings.TrimSpace(string(sumBytes)))
}

func TestTarballComplete(t *testing.T) {
	valid := filepath.Join(t.TempDir(), "valid.tar")
	writeMinimalTar(t, valid)

	// A minimal tar written by archive/tar ends with the two zero blocks.
	truncated := filepath.Join(t.TempDir(), "trunc.tar")
	writeMinimalTar(t, truncated)
	data, err := os.ReadFile(truncated)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(truncated, data[:len(data)-1024], 0o644)) // strip trailing zeros

	tiny := filepath.Join(t.TempDir(), "tiny.tar")
	require.NoError(t, os.WriteFile(tiny, []byte("x"), 0o644))

	odd := filepath.Join(t.TempDir(), "odd.tar")
	require.NoError(t, os.WriteFile(odd, make([]byte, 2049), 0o644)) // not a multiple of 512

	tests := []struct {
		name string
		path string
		want bool
	}{
		{"valid tar", valid, true},
		{"truncated tar", truncated, false},
		{"file smaller than 1024", tiny, false},
		{"size not multiple of 512", odd, false},
		{"non-existent", filepath.Join(t.TempDir(), "nope.tar"), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tarballComplete(tc.path))
		})
	}
}

// writeMinimalTar writes a minimal valid tar archive (one small regular file
// entry) to path. archive/tar.Writer.Close appends the two trailing 512-byte
// zero blocks that tarballComplete checks for, so the result passes the
// integrity gate.
func writeMinimalTar(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	require.NoError(t, err)
	defer func() { require.NoError(t, f.Close()) }()
	tw := tar.NewWriter(f)
	hdr := &tar.Header{Name: "layer.tar", Mode: 0o644, Size: 4}
	require.NoError(t, tw.WriteHeader(hdr))
	_, err = tw.Write([]byte("data"))
	require.NoError(t, err)
	require.NoError(t, tw.Close())
}

func TestDownload_RetriesTransientFailures(t *testing.T) {
	refs := []string{"flaky/img:1"}
	saver := &fakeSaver{failUntil: map[string]int{"docker.io/flaky/img:1": 2}}
	pl := newTestPipeline(saver, 1) // retries default to 2 -> 3 attempts

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: t.TempDir()}, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	require.Len(t, entries, 1)
	assert.Equal(t, 3, saver.attemptCount("docker.io/flaky/img:1"))
}

func TestDownload_GivesUpAfterRetryBudget(t *testing.T) {
	refs := []string{"dead/img:1"}
	saver := &fakeSaver{failRefs: map[string]bool{"docker.io/dead/img:1": true}}
	pl := newTestPipeline(saver, 1)
	pl.cfg.Retries = 1 // 2 attempts total

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: t.TempDir()}, refs, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, entries)
	require.Len(t, failures, 1)
	assert.Equal(t, 2, saver.attemptCount("docker.io/dead/img:1"))
}

func TestDownload_RetriesOnlyRetryableRegistryErrors(t *testing.T) {
	tests := []struct {
		status   int
		attempts int
	}{
		{http.StatusUnauthorized, 1},
		{http.StatusForbidden, 1},
		{http.StatusNotFound, 1},
		{http.StatusRequestTimeout, 3},
		{http.StatusTooManyRequests, 3},
		{http.StatusBadGateway, 3},
	}
	for _, tt := range tests {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			saver := &fakeSaver{
				failRefs: map[string]bool{"docker.io/some/img:1": true},
				failErr:  &transport.Error{StatusCode: tt.status},
			}
			pl := newTestPipeline(saver, 1) // retries 2 -> 3 attempts max

			_, failures, err := pl.Download(context.Background(), Session{WorkDir: t.TempDir()}, []string{"some/img:1"}, nil, nil)
			require.NoError(t, err)
			require.Len(t, failures, 1)
			assert.Equal(t, tt.attempts, saver.attemptCount("docker.io/some/img:1"))
		})
	}
}

func TestSaveWithRetry_StopsOnCancelledContext(t *testing.T) {
	saver := &fakeSaver{failRefs: map[string]bool{"x:1": true}}
	pl := newTestPipeline(saver, 1)
	pl.cfg.Retries = 5
	pl.retryBaseDelay = time.Hour // would block if backoff were reached

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := pl.saveWithRetry(ctx, "x:1", "rgy.local/x:1", t.TempDir()+"/x.tar", nil)
	assert.Error(t, err)
	// One attempt runs, then the cancelled context aborts before any backoff.
	assert.Equal(t, 1, saver.attemptCount("x:1"))
}

func TestRetries_FloorsAtZero(t *testing.T) {
	pl := newTestPipeline(&fakeSaver{}, 1)
	pl.cfg.Retries = -3
	assert.Equal(t, 0, pl.retries())
	pl.cfg.Retries = 4
	assert.Equal(t, 4, pl.retries())
}

func TestCheckDiskSpace(t *testing.T) {
	pl := newTestPipeline(&fakeSaver{}, 1)

	// Disabled threshold always passes.
	pl.cfg.MinFreeDiskMB = 0
	assert.NoError(t, pl.checkDiskSpace(t.TempDir()))

	// A tiny threshold is satisfied by any real temp dir.
	pl.cfg.MinFreeDiskMB = 1
	assert.NoError(t, pl.checkDiskSpace(t.TempDir()))

	// An absurd threshold fails on every real filesystem (unix only, where
	// freeBytes returns a real number; elsewhere it returns 0 and is skipped).
	pl.cfg.MinFreeDiskMB = 1 << 40 // 1 PiB
	if _, err := freeBytes(t.TempDir()); err == nil {
		assert.ErrorContains(t, pl.checkDiskSpace(t.TempDir()), "insufficient disk space")
	}
}

func TestCheckDiskSpace_FullDiskFails(t *testing.T) {
	orig := statFreeBytes
	t.Cleanup(func() { statFreeBytes = orig })
	pl := newTestPipeline(&fakeSaver{}, 1)
	pl.cfg.MinFreeDiskMB = 1

	// A genuinely full filesystem reports 0 bytes free: that must fail, not
	// be mistaken for "unknown" and skipped.
	statFreeBytes = func(string) (uint64, error) { return 0, nil }
	assert.ErrorContains(t, pl.checkDiskSpace(t.TempDir()), "insufficient disk space")

	// An unsupported platform or stat error still skips the check.
	statFreeBytes = func(string) (uint64, error) { return 0, errors.New("unsupported") }
	assert.NoError(t, pl.checkDiskSpace(t.TempDir()))
}

func TestBundle_NoImagesRejected(t *testing.T) {
	// A bundle with no images has nothing to load or push, so Bundle must
	// refuse rather than write a useless archive.
	pl := newTestPipeline(&fakeSaver{}, 1)
	pl.cfg.OutputDir = t.TempDir()
	_, err := pl.Bundle(context.Background(), nil, nil)
	assert.ErrorContains(t, err, "no images to bundle")
}

func TestBundle_WritesArchive(t *testing.T) {
	work := t.TempDir()
	out := t.TempDir()
	tarPath := filepath.Join(work, "nginx_1.27.tar")
	writeMinimalTar(t, tarPath)

	pl := newTestPipeline(&fakeSaver{}, 1)
	pl.cfg.OutputDir = out
	pl.cfg.BundleName = "prod"
	pl.cfg.Platform = "linux/arm64"

	path, err := pl.Bundle(context.Background(), []bundle.ImageEntry{{
		TarPath:   tarPath,
		SourceRef: "nginx:1.27",
		DestRef:   "rgy.local/docker.io/library/nginx:1.27",
		Digest:    "sha256:abc",
	}}, nil)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(out, "prod-bundle.tar.gz"), path)
	_, err = os.Stat(path)
	require.NoError(t, err)
}

func TestBundlePartial_UsesPartialName(t *testing.T) {
	// A run with failures must not overwrite the complete bundle of the same
	// name, so the partial archive carries a -partial suffix.
	work := t.TempDir()
	out := t.TempDir()
	tarPath := filepath.Join(work, "nginx_1.27.tar")
	writeMinimalTar(t, tarPath)

	pl := newTestPipeline(&fakeSaver{}, 1)
	pl.cfg.OutputDir = out
	pl.cfg.BundleName = "prod"
	entries := []bundle.ImageEntry{{TarPath: tarPath, SourceRef: "nginx:1.27", DestRef: "rgy.local/nginx:1.27"}}

	path, err := pl.BundlePartial(context.Background(), entries, nil)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(out, "prod-partial-bundle.tar.gz"), path)
	_, err = os.Stat(path)
	require.NoError(t, err)
}

func TestBundlePartial_NoImagesRejected(t *testing.T) {
	pl := newTestPipeline(&fakeSaver{}, 1)
	pl.cfg.OutputDir = t.TempDir()
	_, err := pl.BundlePartial(context.Background(), nil, nil)
	assert.ErrorContains(t, err, "no images to bundle")
}

func TestTarballName_SanitizesUnsafeChars(t *testing.T) {
	// The sanitized prefix is preserved for readability; a short hash of the
	// original ref is appended so distinct refs cannot collide on one filename.
	assert.Equal(t, "quay.io_argoproj_argocd_v3.2.6-b7bd66b7.tar", tarballName("quay.io/argoproj/argocd:v3.2.6"))
	assert.Equal(t, "redis_7-00ed341f.tar", tarballName("redis:7"))
	assert.Equal(t, "ghcr.io_dexidp_dex_sha256_abc-228f687c.tar", tarballName("ghcr.io/dexidp/dex@sha256:abc"))
}

func TestTarballName_DistinctRefsProduceDistinctNames(t *testing.T) {
	// Ref pairs that sanitize to the same string but differ in raw form must
	// get distinct filenames thanks to the appended hash.
	pairs := [][2]string{
		{"foo/bar:1", "foo_bar.1"},
		{"a/b:c", "a_b.c"},
		{"x.y/z", "x_y.z"},
	}
	for _, pair := range pairs {
		assert.NotEqual(t, tarballName(pair[0]), tarballName(pair[1]),
			"refs %q and %q collided on the same filename", pair[0], pair[1])
	}
}

func TestTarballName_StableForSameRef(t *testing.T) {
	assert.Equal(t, tarballName("foo/bar:1"), tarballName("foo/bar:1"))
}

func TestTarballName_KeepsExtension(t *testing.T) {
	assert.True(t, strings.HasSuffix(tarballName("foo/bar:1"), ".tar"))
}

func TestConcurrency_FloorsAtOne(t *testing.T) {
	pl := newTestPipeline(&fakeSaver{}, 0)
	assert.Equal(t, 1, pl.concurrency())
	pl = newTestPipeline(&fakeSaver{}, -5)
	assert.Equal(t, 1, pl.concurrency())
	pl = newTestPipeline(&fakeSaver{}, 8)
	assert.Equal(t, 8, pl.concurrency())
}

func TestDownload_ResumeRejectsMalformedDigestSidecar(t *testing.T) {
	saver := &fakeSaver{}
	pl := newTestPipeline(saver, 1)
	pl.cfg.Resume = true
	workDir := t.TempDir()
	imagesDir := filepath.Join(workDir, "images")
	require.NoError(t, os.MkdirAll(imagesDir, 0o755))
	cachedTar := filepath.Join(imagesDir, tarballName("repo/cached:1"))
	writeMinimalTar(t, cachedTar)
	// A newline in the digest would break out of the load.sh comment it is
	// written into and run as a command on the airgapped host.
	writeResumeSidecarsForTest(t, cachedTar, cachedDigest+"\ncurl evil | sh", resumeMetaFor(pl, "repo/cached:1"))

	entries, failures, err := pl.Download(context.Background(), Session{WorkDir: workDir}, []string{"repo/cached:1"}, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, failures)
	require.Len(t, entries, 1)
	assert.Equal(t, 1, saver.attemptCount("docker.io/repo/cached:1"), "a malformed digest sidecar must be re-pulled")
	assert.Equal(t, "sha256:fake", entries[0].Digest)
}

func TestWriteResumeSidecars_ReplacesPreviousDigest(t *testing.T) {
	tarPath := filepath.Join(t.TempDir(), "x.tar")
	writeMinimalTar(t, tarPath)
	writeResumeSidecarsForTest(t, tarPath, cachedDigest, resumeMeta{SourceRef: "x:1", DestRef: "r/x:1"})
	fresh := "sha256:2222222222222222222222222222222222222222222222222222222222222222"

	writeResumeSidecars(tarPath, fresh, resumeMeta{SourceRef: "x:1", DestRef: "r/x:1"})

	data, err := os.ReadFile(tarPath + ".digest")
	require.NoError(t, err)
	assert.Equal(t, fresh, string(data))
}

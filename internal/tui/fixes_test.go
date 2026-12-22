package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/julienhmmt/dockerdownloader/pkg/bundle"
	"github.com/julienhmmt/dockerdownloader/pkg/imagelist"
	"github.com/julienhmmt/dockerdownloader/pkg/pipeline"
)

// Every list screen must fit the terminal, whatever the list length, scroll
// position, or status line; otherwise the title or the keys scroll off.
func TestListScreensFitTheTerminal(t *testing.T) {
	longErr := errors.New("GET https://quay.io/v2/org/app/manifests/v1: MANIFEST_UNKNOWN: manifest unknown; map[Tag:v1] unexpected status code 404 Not Found")
	for _, size := range [][2]int{{80, 24}, {60, 24}, {120, 30}, {80, 50}} {
		for _, n := range []int{1, 12, 60} {
			m := newTestModel()
			m.width, m.height = size[0], size[1]
			m.reviewImages, m.cacheSelected = nil, map[string]bool{}
			for i := range n {
				ref := fmt.Sprintf("registry.example.com/some/rather/long/path/to/an/image/application-%02d:v1.2.3", i)
				m.reviewImages = append(m.reviewImages, imagelist.Image{Ref: ref, Selected: true})
				m.failures = append(m.failures, pipeline.ImageFailure{Ref: ref, Err: longErr})
				m.cacheEntries = append(m.cacheEntries, pipeline.CacheEntry{TarPath: ref, Name: ref, Size: 1 << 20})
				m.cacheSelected[ref] = true
			}
			for _, s := range []state{stateReview, stateDownloadReview, statePurge, statePurgeConfirm} {
				for _, status := range []string{"", stillStoppingStatus} {
					for _, cursor := range []int{0, n / 2, n - 1} {
						m.state, m.status = s, status
						m.reviewCursor, m.failCursor, m.cacheCursor = cursor, cursor, cursor
						m.ensureReviewCursorVisible()
						m.ensureFailCursorVisible()
						m.ensureCacheCursorVisible()
						out := m.render()
						name := fmt.Sprintf("size %v, %d items, state %d, cursor %d, status %q", size, n, s, cursor, status)
						assert.LessOrEqual(t, lipgloss.Height(out), size[1], name)
						if s != statePurgeConfirm {
							assert.Contains(t, out, "▸", name)
						}
					}
				}
			}
		}
	}
}

func TestDownloading_ShowsFailuresSoFar(t *testing.T) {
	m := newTestModel()
	m.state = stateDownloading
	got, _ := m.Update(progressMsg{current: 3, total: 5, failed: 2, ref: "x:1"})
	assert.Contains(t, got.(model).render(), "2 failed so far")
	assert.NotContains(t, got.(model).render(), "ctrl+t", "the theme menu is disabled while downloading")
}

func TestRetry_KeepsListOrder(t *testing.T) {
	m := newTestModel()
	m.state = stateDownloading
	m.runRefs = []string{"a:1", "b:1", "c:1"}
	m.entries = []bundle.ImageEntry{{SourceRef: "a:1"}, {SourceRef: "c:1"}}
	got, _ := m.Update(downloadDoneMsg{entries: []bundle.ImageEntry{{SourceRef: "b:1"}}})
	var refs []string
	for _, e := range got.(model).entries {
		refs = append(refs, e.SourceRef)
	}
	assert.Equal(t, m.runRefs, refs)
}

func TestErrorScreen_RetriesFailedBundle(t *testing.T) {
	m := newTestModel()
	m.state, m.errStep, m.err = stateError, stepBundle, errors.New("disk full")
	m.entries = []bundle.ImageEntry{{SourceRef: "a:1"}}
	assert.Contains(t, m.render(), "retry bundle")
	got, cmd := m.handleKey(keyPress("r"))
	assert.Equal(t, stateBundling, got.(model).state)
	assert.NotNil(t, cmd)

	m.errStep = "work dir"
	assert.NotContains(t, m.render(), "retry bundle")
	got, cmd = m.handleKey(keyPress("r"))
	assert.Equal(t, stateError, got.(model).state)
	assert.Nil(t, cmd)
}

func TestShutdown_WaitsForBundleAndLeavesNoArchive(t *testing.T) {
	out := t.TempDir()
	m := newTestModel()
	m.cfg.OutputDir = out
	m.pipeline = pipeline.New(m.cfg, m.logger)
	tarPath := filepath.Join(t.TempDir(), "a.tar")
	require.NoError(t, os.WriteFile(tarPath, make([]byte, 64<<20), 0o600))
	m.entries = []bundle.ImageEntry{{TarPath: tarPath, SourceRef: "a:1", DestRef: "r/a:1"}}

	got, _ := m.startBundle()
	m = got.(model)
	done := make(chan struct{})
	go func() {
		defer close(done)
		bundleCmd(m.ctx, m.pipeline, m.entries, false, m.bundling)()
	}()
	require.Eventually(t, func() bool {
		left, _ := os.ReadDir(out)
		return len(left) > 0
	}, 5*time.Second, time.Millisecond)
	m.shutdown()
	<-done

	left, err := os.ReadDir(out)
	require.NoError(t, err)
	for _, f := range left {
		assert.False(t, strings.HasPrefix(f.Name(), "."), "unfinished archive left behind: %s", f.Name())
	}
}

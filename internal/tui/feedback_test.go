package tui

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/julienhmmt/dockerdownloader/pkg/bundle"
	"github.com/julienhmmt/dockerdownloader/pkg/config"
	"github.com/julienhmmt/dockerdownloader/pkg/imagelist"
	"github.com/julienhmmt/dockerdownloader/pkg/pipeline"
)

func TestHelp_OpensAndReturnsToEachScreen(t *testing.T) {
	for _, s := range []state{stateReview, statePurge, stateDownloadReview} {
		m := busyModel(config.ThemeAuto, 80, 24)
		m.state = s
		got, _ := m.handleKey(keyPress("?"))
		help := got.(model)
		require.Equal(t, stateHelp, help.state)
		out := stripANSI(help.render())
		for _, k := range helpKeys(s) {
			assert.Contains(t, out, k.key)
			assert.Contains(t, out, k.does)
		}
		got, _ = help.handleKey(keyPress("esc"))
		assert.Equal(t, s, got.(model).state)
	}
	m := newTestModel()
	m.state = stateAddImage
	got, _ := m.handleKey(keyPress("?"))
	assert.Equal(t, stateAddImage, got.(model).state, "? must reach the text field")
}

func TestQuit_WarnsBeforeLosingDownloads(t *testing.T) {
	for s, key := range map[state]string{stateReview: "esc", stateDownloadReview: "q", stateError: "q"} {
		m := busyModel(config.ThemeAuto, 80, 24)
		m.state = s
		m.session = pipeline.Session{WorkDir: t.TempDir(), TempWorkDir: true}

		got, cmd := m.handleKey(keyPress(key))
		warned := got.(model)
		require.Nil(t, cmd, "state %d", s)
		assert.Contains(t, warned.status, "will be lost")
		assert.Contains(t, stripANSI(warned.render()), "will be lost")

		_, cmd = warned.handleKey(keyPress(key))
		assert.NotNil(t, cmd, "the second press quits")

		got, _ = warned.handleKey(keyPress("j"))
		_, cmd = got.(model).handleKey(keyPress(key))
		assert.Nil(t, cmd, "another key in between disarms")

		m.session.TempWorkDir = false
		_, cmd = m.handleKey(keyPress(key))
		assert.NotNil(t, cmd, "a persistent work dir loses nothing")
	}
}

func TestRemove_CanBeUndone(t *testing.T) {
	m := newTestModel()
	m.state = stateReview
	want := append([]imagelist.Image{}, m.reviewImages...)
	got, _ := m.handleKey(keyPress("d"))
	m = got.(model)
	require.Len(t, m.reviewImages, 1)
	assert.Contains(t, m.status, "Press u to undo")
	got, _ = m.handleKey(keyPress("u"))
	m = got.(model)
	assert.Equal(t, want, m.reviewImages)
	got, _ = m.handleKey(keyPress("u"))
	assert.Equal(t, want, got.(model).reviewImages, "undo works once")
}

func TestAddImage_RefusesAnImageAlreadyListed(t *testing.T) {
	m := newTestModel()
	m.state = stateAddImage
	m.reviewImages = []imagelist.Image{{Ref: "nginx:1.27"}}
	m.addInput.SetValue("docker.io/library/nginx:1.27")
	got, _ := m.handleKey(keyPress("enter"))
	assert.Equal(t, stateAddImage, got.(model).state)
	assert.Contains(t, got.(model).status, "already in the list")
}

func TestFailures_ShowTheReasonAndTheFullError(t *testing.T) {
	m := newTestModel()
	m.state = stateDownloadReview
	m.failures = []pipeline.ImageFailure{{Ref: "redis:7", Err: &transport.Error{StatusCode: 404}}}
	out := stripANSI(m.render())
	assert.Contains(t, out, "image or tag not found")
	assert.Contains(t, out, "404")
}

func TestDone_NamesAPartialBundle(t *testing.T) {
	m := newTestModel()
	m.state = stateDone
	m.entries = []bundle.ImageEntry{{SourceRef: "a:1"}}
	assert.Contains(t, m.render(), "✓ Bundle created")
	assert.Contains(t, m.render(), "1 image")
	m.failures = []pipeline.ImageFailure{{Ref: "b:1", Err: errors.New("x")}}
	assert.Contains(t, m.render(), "Partial bundle created")
	assert.NotContains(t, m.render(), "✓")
}

func TestBundling_ReportsProgress(t *testing.T) {
	m := newTestModel()
	m.cfg.OutputDir = t.TempDir()
	m.pipeline = pipeline.New(m.cfg, m.logger)
	tarPath := filepath.Join(t.TempDir(), "a.tar")
	require.NoError(t, os.WriteFile(tarPath, make([]byte, 3<<20), 0o600))
	m.entries = []bundle.ImageEntry{{TarPath: tarPath, SourceRef: "a:1", DestRef: "r/a:1"}}
	got, _ := m.startBundle()
	m = got.(model)
	msg := bundleCmd(m.ctx, m.pipeline, m.entries, false, m.bundling)()
	require.IsType(t, doneMsg{}, msg)
	assert.EqualValues(t, 3<<20, m.bundling.written.Load())
	assert.EqualValues(t, 3<<20, m.bundling.total.Load())
	assert.Contains(t, stripANSI(m.render()), "3.0 MiB / 3.0 MiB")
}

func BenchmarkRender(b *testing.B) {
	for name, s := range map[string]state{"review": stateReview, "downloading": stateDownloading} {
		b.Run(name, func(b *testing.B) {
			m := busyModel(config.ThemeDark, 120, 40)
			m.state = s
			for b.Loop() {
				_ = m.render()
			}
		})
	}
}

func TestThrottle_LimitsEachImageSeparately(t *testing.T) {
	due := throttle(time.Hour)
	assert.True(t, due("a"))
	assert.False(t, due("a"))
	assert.True(t, due("b"))
}

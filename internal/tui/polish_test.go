package tui

import (
	"errors"
	"fmt"
	"image/color"
	"math"
	"strings"
	"testing"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/julienhmmt/dockerdownloader/pkg/bundle"
	"github.com/julienhmmt/dockerdownloader/pkg/config"
	"github.com/julienhmmt/dockerdownloader/pkg/imagelist"
	"github.com/julienhmmt/dockerdownloader/pkg/pipeline"
)

// busyModel fills every screen with long content.
func busyModel(theme string, width, height int) model {
	m := newTestModel()
	m.cfg.Theme = theme
	m.cfg.RegistryPrefix = "registry.example.com/mirror"
	m.applyTheme()
	sized, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	m = sized.(model)
	m.reviewImages = nil
	for i := range 20 {
		ref := fmt.Sprintf("registry.example.com/some/rather/long/path/application-%02d:v1.2.3", i)
		m.reviewImages = append(m.reviewImages, imagelist.Image{Ref: ref, Selected: i%2 == 0})
		m.imageProgress[ref] = imageProgress{written: 150 << 20, total: 400 << 20}
		m.failures = append(m.failures, pipeline.ImageFailure{Ref: ref, Err: errors.New(strings.Repeat("unauthorized ", 15))})
		m.cacheEntries = append(m.cacheEntries, pipeline.CacheEntry{TarPath: ref, Name: ref, Size: 1 << 20})
		m.cacheSelected[ref] = true
	}
	m.downTotal, m.downCurrent, m.downFailed = 20, 7, 1
	m.entries = []bundle.ImageEntry{{SourceRef: "a:1"}}
	m.bundlePath = "/home/user/projects/airgap/archives/production-2026-12-22T10-13-16Z-partial.tar.gz"
	m.err = errors.New("write: no space left on device")
	m.themeBeforeMenu = theme
	return m
}

var allStates = []state{
	stateReview, stateAddImage, stateDownloading, stateDownloadReview, stateBundling,
	stateDone, stateError, stateThemeMenu, statePurge, statePurgeConfirm, stateHelp,
}

func TestEveryScreenFitsAndKeepsItsKeys(t *testing.T) {
	lastKey := map[state]string{
		stateReview: "quit", stateAddImage: "cancel", stateDownloading: "quit", stateDownloadReview: "quit",
		stateBundling: "quit", stateDone: "quit", stateError: "quit", stateThemeMenu: "cancel",
		statePurge: "back", statePurgeConfirm: "cancel", stateHelp: "close",
	}
	for _, size := range [][2]int{{40, 15}, {80, 12}, {60, 20}, {80, 24}, {40, 24}, {120, 40}} {
		for _, s := range allStates {
			for _, status := range []string{"", stillStoppingStatus} {
				m := busyModel(config.ThemeAuto, size[0], size[1])
				m.state, m.status = s, status
				out := m.render()
				name := fmt.Sprintf("size %v, state %d, status %q", size, s, status)
				assert.LessOrEqual(t, lipgloss.Height(out), size[1], name)
				assert.LessOrEqual(t, lipgloss.Width(out), size[0], name)
				lines := strings.Split(strings.TrimSpace(stripANSI(out)), "\n")
				assert.Contains(t, strings.Join(lines[max(0, len(lines)-4):], "\n"), lastKey[s], name)
			}
		}
	}
}

// Inside the panel, no cell may fall back to the host terminal's colors: with a
// named theme they can be unreadable on the theme's background.
func TestNamedThemes_LeaveNoUnstyledCell(t *testing.T) {
	for _, theme := range config.ThemeMenu {
		if !config.ThemeIsForced(theme) {
			continue
		}
		for _, s := range allStates {
			m := busyModel(theme, 80, 24)
			m.state = s
			for _, line := range strings.Split(m.render(), "\n") {
				_, inside, found := strings.Cut(line, "│")
				if !found {
					continue
				}
				inside = inside[:strings.LastIndex(inside, "│")]
				segments := strings.Split(inside, "\x1b[m")
				// The first segment closes the border, the last opens the other one.
				for _, segment := range segments[1 : len(segments)-1] {
					assert.True(t, segment == "" || strings.HasPrefix(segment, "\x1b["),
						"theme %s, state %d: unstyled text %q", theme, s, segment)
				}
			}
		}
	}
}

func TestPalettes_SecondaryTextContrast(t *testing.T) {
	luminance := func(c color.Color) float64 {
		r, g, b, _ := c.RGBA()
		channel := func(v uint32) float64 {
			f := float64(v) / 0xffff
			if f <= 0.03928 {
				return f / 12.92
			}
			return math.Pow((f+0.055)/1.055, 2.4)
		}
		return 0.2126*channel(r) + 0.7152*channel(g) + 0.0722*channel(b)
	}
	for _, theme := range config.ThemeMenu {
		p := resolvePalette(theme, true)
		for name, c := range map[string]color.Color{
			"accent": p.accent, "primary": p.primary, "secondary": p.secondary,
			"muted": p.muted, "faint": p.faint, "good": p.good, "bad": p.bad,
		} {
			a, b := luminance(c), luminance(p.surface)
			ratio := (max(a, b) + 0.05) / (min(a, b) + 0.05)
			assert.GreaterOrEqual(t, ratio, 4.5, "theme %s, %s", theme, name)
		}
	}
}

func TestDownloadReview_EscGoesBackAndKeepsImages(t *testing.T) {
	m := busyModel(config.ThemeAuto, 80, 24)
	m.state = stateDownloadReview
	m.session = pipeline.Session{WorkDir: t.TempDir(), TempWorkDir: true}
	got, cmd := m.handleKey(keyPress("esc"))
	back := got.(model)
	assert.Nil(t, cmd)
	assert.NoError(t, back.ctx.Err())
	assert.Equal(t, stateReview, back.state)
	assert.Equal(t, m.session, back.session, "the work dir is reused by the next run")
	assert.True(t, back.statusInfo)
	assert.Contains(t, back.status, "1 image already downloaded")
}

func TestStatus_OnlyProblemsUseTheErrorColor(t *testing.T) {
	m := newTestModel()
	m.setInfo("Purged 1 image(s).")
	assert.Equal(t, m.styles.secondary.Render(m.status), m.renderStatus())
	m.setStatus("Invalid image reference.")
	assert.Equal(t, m.styles.errorMsg.Render(m.status), m.renderStatus())
}

func TestAddImage_ShowsTheWholePlaceholder(t *testing.T) {
	m := newTestModel()
	m.state = stateAddImage
	m.addInput.Focus()
	assert.Contains(t, stripANSI(m.render()), "registry/repo:tag")
}

func TestSpinner_StopsWhenIdle(t *testing.T) {
	m := newTestModel()
	_, cmd := m.Update(spinner.TickMsg{})
	assert.Nil(t, cmd)
	m.state = stateDownloading
	_, cmd = m.Update(spinner.TickMsg{})
	assert.NotNil(t, cmd)
}

func TestExitSummary(t *testing.T) {
	m := busyModel(config.ThemeAuto, 80, 24)
	m.state = stateReview
	assert.Empty(t, m.exitSummary())
	m.state = stateDone
	require.Contains(t, m.exitSummary(), "\n  dockerdownloader verify "+m.bundlePath+"\n")
	assert.Contains(t, m.exitSummary(), "\n  tar xzf "+m.bundlePath+" && ./load.sh\n")
}

func TestProgressBar_FollowsTheTheme(t *testing.T) {
	m := newTestModel()
	m.cfg.Theme = config.ThemeMatrix
	m.applyTheme()
	fresh := newModel(m.cfg, m.logger, nil)
	assert.Equal(t, fresh.progress.ViewAs(0.5), m.progress.ViewAs(0.5))
}

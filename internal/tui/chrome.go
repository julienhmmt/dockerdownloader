package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
)

// maxFrameWidth caps the bordered panel so content stays readable on wide
// terminals; on narrow ones the panel shrinks to fit.
const maxFrameWidth = 76

// compact reports whether the terminal is too small for the full layout.
// Screens then drop secondary lines and shorten their help so the list and the
// main keys stay visible.
func (m model) compact() bool {
	if m.width <= 0 || m.height <= 0 {
		return false
	}
	return m.height < 20 || (m.width < 60 && m.height < 30)
}

// frame wraps screen content in the app's bordered panel and centers it in the
// terminal when the window size is known. foot, when non-empty, is the key help
// shown at the bottom: if the content is too tall for the terminal, the end of
// body is cut rather than foot, so the keys always stay visible.
func (m model) frame(body, foot string) string {
	inner := maxFrameWidth
	if m.width > 0 {
		inner = max(0, min(maxFrameWidth, m.width-4))
	}
	style := m.styles.frame.Width(inner)
	if m.compact() {
		style = style.Padding(0, 2)
	}
	sized := m.width > 0 && m.height > 0 && !m.measuring

	wrap := lipgloss.NewStyle().Width(m.reviewFrameInnerWidth())
	body = wrap.Render(body)
	if foot != "" {
		foot = "\n\n" + wrap.Render(foot)
	}
	if sized {
		space := m.height - style.GetVerticalFrameSize() - strings.Count(foot, "\n")
		if lines := strings.Split(body, "\n"); len(lines) > space {
			body = strings.Join(lines[:max(1, space)], "\n")
		}
	}

	boxed := style.Render(m.styles.keepBase(body + foot))
	if !sized {
		return boxed
	}
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, boxed)
}

// screen composes a titled panel: accent title, optional subtitle, a body, and
// a dim help footer, all inside the bordered frame. When m.status is set it is
// rendered above the help line as soft feedback (not stateError).
func (m model) screen(title, subtitle, body, help string) string {
	parts := []string{m.styles.title.Render(title)}
	if subtitle != "" {
		parts = append(parts, m.styles.subtitle.Render(subtitle))
	}
	parts = append(parts, "", body)
	if m.status != "" {
		parts = append(parts, "", m.renderStatus())
	}
	return m.frame(lipgloss.JoinVertical(lipgloss.Left, parts...), m.renderHelp(help))
}

// renderStatus renders the status line: problems stand out in the error color,
// confirmations and plain information do not.
func (m model) renderStatus() string {
	if m.statusInfo {
		return m.styles.secondary.Render(m.status)
	}
	return m.styles.errorMsg.Render(m.status)
}

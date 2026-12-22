package tui

import "charm.land/lipgloss/v2"

// chromeRows returns the number of terminal rows a screen uses around its list,
// by rendering it with a one-row list. Measuring rather than guessing keeps the
// frame inside the terminal when the help, status, or error text wraps.
func (m model) chromeRows(render func(m model, rows string) string) int {
	m.height = 0 // skip the vertical centering, which pads to the full height
	return lipgloss.Height(render(m, "x")) - 1
}

// listViewport returns the first visible index and number of items that fit in
// a framed list body for the current terminal height, clamped to n items.
// chrome is the row count around the list and perItem the rows of one item. Two
// rows are kept for the "more" markers when the list does not fit.
func (m model) listViewport(n, offset, chrome, perItem int) (start, visible int) {
	if n == 0 {
		return 0, 0
	}
	if m.width == 0 || m.height == 0 {
		visible = 20 // tests / pre-WindowSizeMsg
	} else {
		space := m.height - chrome
		if n*perItem > space {
			space -= 2
		}
		visible = max(1, space/perItem)
	}
	visible = min(visible, n)
	return min(max(offset, 0), n-visible), visible
}

// clampListCursor keeps cursor inside [0,n) and scrolls offset so the cursor
// stays inside the window of visible rows. n == 0 resets both.
func clampListCursor(n, cursor, offset, visible int) (int, int) {
	if n == 0 {
		return 0, 0
	}
	cursor = min(max(cursor, 0), n-1)
	if cursor < offset {
		offset = cursor
	}
	if cursor >= offset+visible {
		offset = cursor - visible + 1
	}
	return cursor, max(offset, 0)
}

// reviewViewport returns the first visible index and number of image rows that
// fit in the review body for the current terminal height.
func (m model) reviewViewport() (start, visible int) {
	return m.listViewport(len(m.reviewImages), m.reviewOffset, m.chromeRows(model.reviewScreen), 1)
}

// ensureReviewCursorVisible scrolls reviewOffset so reviewCursor stays inside
// the visible window after navigation or list mutations.
func (m *model) ensureReviewCursorVisible() {
	_, visible := m.reviewViewport()
	m.reviewCursor, m.reviewOffset = clampListCursor(len(m.reviewImages), m.reviewCursor, m.reviewOffset, visible)
}

// cacheViewport returns the first visible index and number of cache rows that
// fit in the purge body for the current terminal height.
func (m model) cacheViewport() (start, visible int) {
	return m.listViewport(len(m.cacheEntries), m.cacheOffset, m.chromeRows(model.purgeScreen), 1)
}

// failViewport returns the first visible index and number of failures (two rows
// each: the reference and its error) that
// fit in the download-review body for the current terminal height.
func (m model) failViewport() (start, visible int) {
	return m.listViewport(len(m.failures), m.failOffset, m.chromeRows(model.failureScreen), 2)
}

// ensureFailCursorVisible scrolls failOffset so failCursor stays inside the
// visible window after navigation or list mutations.
func (m *model) ensureFailCursorVisible() {
	_, visible := m.failViewport()
	m.failCursor, m.failOffset = clampListCursor(len(m.failures), m.failCursor, m.failOffset, visible)
}

// ensureCacheCursorVisible scrolls cacheOffset so cacheCursor stays inside the
// visible window after navigation or list mutations.
func (m *model) ensureCacheCursorVisible() {
	_, visible := m.cacheViewport()
	m.cacheCursor, m.cacheOffset = clampListCursor(len(m.cacheEntries), m.cacheCursor, m.cacheOffset, visible)
}

// reviewFrameInnerWidth returns the content width inside the review frame
// (panel width minus border and horizontal padding).
func (m model) reviewFrameInnerWidth() int {
	inner := maxFrameWidth
	if m.width > 0 {
		inner = max(0, min(maxFrameWidth, m.width-4))
	}
	// The frame width covers its border (2) and its horizontal padding (4).
	return max(10, inner-6)
}

// reviewRowWidth is the full width of a review checklist row (for full-line hover).
func (m model) reviewRowWidth() int {
	return m.reviewFrameInnerWidth()
}

// reviewInnerWidth returns the max display width available for an image ref.
func (m model) reviewInnerWidth() int {
	// "▸ " (2) + "[x]" (3) + space (1) = 6 prefix cells before the ref.
	return max(10, m.reviewFrameInnerWidth()-6)
}

// truncateMiddle shortens s so its display width is at most maxW, replacing
// the middle with an ellipsis. Returns s unchanged when it already fits.
func truncateMiddle(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= maxW {
		return s
	}
	if maxW <= 1 {
		return "…"
	}
	keep := maxW - 1
	left := keep / 2
	right := keep - left
	runes := []rune(s)
	if left+right >= len(runes) {
		return s
	}
	return string(runes[:left]) + "…" + string(runes[len(runes)-right:])
}

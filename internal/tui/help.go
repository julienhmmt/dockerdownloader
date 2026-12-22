package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
)

// keyHelp is one line of the help screen.
type keyHelp struct{ key, does string }

// moveKeys is the number of navigation lines that end every key list.
const moveKeys = 4

// helpKeys lists every key of a screen that offers "?", most useful first.
func helpKeys(s state) []keyHelp {
	move := []keyHelp{
		{"j/k ↓/↑", "move"},
		{"pgdn/pgup", "next, previous page"},
		{"g/G", "first, last"},
		{"ctrl+t", "themes"},
	}
	switch s {
	case stateReview:
		return append([]keyHelp{
			{"enter", "download selection"},
			{"space", "select or unselect"},
			{"A", "select all or none"},
			{"a", "add an image"},
			{"d", "remove from list"},
			{"u", "undo removal"},
			{"p", "purge cache"},
			{"esc", "quit"},
		}, move...)
	case statePurge:
		return append([]keyHelp{
			{"enter", "delete selection"},
			{"space", "select or unselect"},
			{"A", "select all or none"},
			{"esc", "back to the list"},
		}, move...)
	case stateDownloadReview:
		return append([]keyHelp{
			{"r", "retry failed images"},
			{"c", "bundle without them"},
			{"esc", "back to the list"},
			{"q", "quit"},
		}, move...)
	}
	return nil
}

// openHelp shows every key of the current screen.
func (m *model) openHelp() {
	m.helpReturn = m.state
	m.clearStatus()
	m.state = stateHelp
}

// viewHelp renders the key list, in two columns when the terminal is short.
func (m model) viewHelp() string {
	keys := helpKeys(m.helpReturn)
	const keyWidth = 11
	inner := m.reviewFrameInnerWidth()
	columns := 1
	if m.compact() && inner >= 66 {
		columns = 2
	}
	if m.compact() && columns == 1 {
		keys = keys[:len(keys)-moveKeys] // too short for all: the arrows speak for themselves
	}
	perColumn := (len(keys) + columns - 1) / columns
	lines := make([]string, 0, perColumn)
	for i := range perColumn {
		line := ""
		for c := i; c < len(keys); c += perColumn {
			cell := m.styles.selected.Width(keyWidth).Render(keys[c].key) + m.styles.primary.Render(keys[c].does)
			line += cell
			if columns > 1 {
				line += strings.Repeat(" ", max(0, inner/columns-lipgloss.Width(cell)))
			}
		}
		lines = append(lines, line)
	}
	body := strings.Join(lines, "\n")
	if m.compact() {
		return m.frame(body, m.renderHelp("esc close"))
	}
	return m.screen("Keys", "", body, "esc close")
}

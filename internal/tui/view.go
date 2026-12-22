package tui

import (
	"fmt"
	"os"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/julienhmmt/dockerdownloader/pkg/config"
)

// View renders the current screen, declaring the alt screen via the v2 tea.View.
func (m model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.WindowTitle = m.windowTitle()
	// Forced light/dark paint a matching terminal background so the palette
	// stays readable when the host terminal theme differs.
	if bg := themeBackground(m.cfg.Theme); bg != nil {
		v.BackgroundColor = bg
	}
	return v
}

// windowTitle names the terminal tab after what is going on, so a long download
// can be followed from another tab.
func (m model) windowTitle() string {
	const app = "dockerdownloader"
	switch m.state {
	case stateDownloading:
		return fmt.Sprintf("%d/%d · %s", m.downCurrent, m.downTotal, app)
	case stateBundling:
		return "bundling · " + app
	case stateDownloadReview:
		return plural(len(m.failures), "failure") + " · " + app
	case stateDone:
		return "done · " + app
	case stateError:
		return "error · " + app
	}
	return app
}

// render returns the content string for the active screen.
func (m model) render() string {
	switch m.state {
	case stateReview:
		return m.viewReview()
	case stateAddImage:
		return m.viewAddImage()
	case stateDownloading:
		return m.viewDownloading()
	case stateDownloadReview:
		return m.viewDownloadReview()
	case stateBundling:
		return m.viewBundling()
	case stateDone:
		return m.viewDone()
	case stateError:
		return m.viewError()
	case stateThemeMenu:
		return m.viewThemeMenu()
	case statePurge:
		return m.viewPurge()
	case statePurgeConfirm:
		return m.viewPurgeConfirm()
	case stateHelp:
		return m.viewHelp()
	}
	return ""
}

// renderHelp splits a help string on newlines, then on " · ", and renders each
// segment's key (first token) in the accent color and its label in the muted
// color. This keeps keybindings discoverable while making the footer recede.
func (m model) renderHelp(help string) string {
	lines := strings.Split(help, "\n")
	rendered := make([]string, len(lines))
	for i, line := range lines {
		segments := strings.Split(line, " · ")
		parts := make([]string, 0, len(segments))
		for _, seg := range segments {
			key, label, found := strings.Cut(seg, " ")
			if !found {
				parts = append(parts, m.styles.selected.Render(seg))
				continue
			}
			parts = append(parts, m.styles.selected.Render(key)+m.styles.help.Render(" "+label))
		}
		rendered[i] = strings.Join(parts, m.styles.faint.Render(" · "))
	}
	return strings.Join(rendered, "\n")
}

// viewReview renders the image checklist inside the app frame. Only a window
// of rows is drawn so long lists remain navigable on short terminals.
func (m model) viewReview() string {
	var rows strings.Builder
	if len(m.reviewImages) == 0 {
		rows.WriteString(m.styles.muted.Render(fmt.Sprintf(
			"No images in the list. Press a to add one, or list them under images: in %s and start again.", m.cfg.ImagesFile)))
	} else {
		start, visible := m.reviewViewport()
		end := start + visible
		if end > len(m.reviewImages) {
			end = len(m.reviewImages)
		}
		refWidth := m.reviewInnerWidth()
		if start > 0 {
			rows.WriteString(m.styles.faint.Render(fmt.Sprintf("↑ %d more", start)))
			rows.WriteString("\n")
		}
		// Body width inside the framed panel so the hover wash spans the whole row.
		rowWidth := m.reviewRowWidth()
		for index := start; index < end; index++ {
			img := m.reviewImages[index]
			cursor := "  "
			if index == m.reviewCursor {
				cursor = "▸ "
			}
			box := "[ ]"
			if img.Selected {
				box = "[x]"
			}
			ref := truncateMiddle(img.Ref, refWidth)
			line := fmt.Sprintf("%s%s %s", cursor, box, ref)
			if index == m.reviewCursor {
				// Full-width soft wash — Width pads trailing cells so the
				// bar spans the whole row, not just the character run.
				line = m.styles.hover.Width(rowWidth).Render(line)
			} else if img.Selected {
				line = fmt.Sprintf("%s%s %s", cursor, m.styles.checked.Render(box), m.styles.primary.Render(ref))
			} else {
				line = m.styles.primary.Render(line)
			}
			rows.WriteString(line)
			if index < end-1 {
				rows.WriteString("\n")
			}
		}
		if end < len(m.reviewImages) {
			rows.WriteString("\n")
			rows.WriteString(m.styles.faint.Render(fmt.Sprintf("↓ %d more", len(m.reviewImages)-end)))
		}
	}

	return m.reviewScreen(rows.String())
}

// reviewScreen frames the image rows with the review title, settings, and help.
func (m model) reviewScreen(rows string) string {
	title := fmt.Sprintf("Images · %s", m.cfg.BundleName)
	subtitle := fmt.Sprintf("%d selected of %d", m.countSelected(), len(m.reviewImages))
	meta := fmt.Sprintf("platform %s · out %s", m.cfg.Platform, m.cfg.OutputDir)
	if m.cfg.RegistryPrefix != "" {
		meta = fmt.Sprintf("prefix %s · %s", m.cfg.RegistryPrefix, meta)
	}
	body := rows
	if !m.compact() {
		body = lipgloss.JoinVertical(lipgloss.Left, rows, "", m.styles.muted.Render(meta))
	}
	help := "enter download · space toggle · a add · d remove · ? keys · esc quit"
	if m.compact() {
		help = "enter download · space toggle · ? keys · esc quit"
	}
	if len(m.reviewImages) == 0 {
		help = "a add · p purge · ? keys · esc quit"
	}
	return m.screen(title, subtitle, body, help)
}

// viewAddImage renders the manual image entry prompt.
func (m model) viewAddImage() string {
	return m.screen("Add an image reference", "", m.addInput.View(), "enter add · ctrl+t themes · esc cancel")
}

// viewDownloading renders the download progress screen: an aggregate bar
// for completed images, plus a per-image mini bar for each in-flight pull
// so the user can see all concurrent downloads advancing.
func (m model) viewDownloading() string {
	// Sort refs for stable display (map iteration order is random).
	refs := make([]string, 0, len(m.imageProgress))
	for ref := range m.imageProgress {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	if len(refs) == 0 {
		return m.downloadingScreen(m.styles.muted.Render("waiting for the registry…"))
	}

	_, visible := m.listViewport(len(refs), 0, m.chromeRows(model.downloadingScreen), 1)
	longest := 0
	for _, ref := range refs[:visible] {
		longest = max(longest, lipgloss.Width(ref))
	}
	lines := make([]string, 0, visible+1)
	for _, ref := range refs[:visible] {
		lines = append(lines, m.downloadRow(ref, longest, m.imageProgress[ref]))
	}
	if hidden := len(refs) - visible; hidden > 0 {
		lines = append(lines, m.styles.faint.Render(fmt.Sprintf("↓ %d more", hidden)))
	}
	return m.downloadingScreen(strings.Join(lines, "\n"))
}

// downloadRow renders one in-flight image on a single line, shrinking then
// dropping its bar when the panel is narrow. longest is the width of the longest
// reference on screen, so the sizes line up in a column.
func (m model) downloadRow(ref string, longest int, p imageProgress) string {
	inner := m.reviewFrameInnerWidth()
	label := m.byteLabel(p.written, p.total)
	bar := ""
	switch {
	case inner >= 66:
		bar = m.miniBar(p.written, p.total, 20) + " "
	case inner >= 44:
		bar = m.miniBar(p.written, p.total, 10) + " "
	}
	refWidth := max(8, inner-lipgloss.Width(bar)-lipgloss.Width(label)-1)
	return bar + m.styles.primary.Render(padRight(truncateMiddle(ref, refWidth), min(longest, refWidth))) + " " + label
}

// downloadingScreen frames the in-flight rows with the overall progress.
func (m model) downloadingScreen(rows string) string {
	percent := 0.0
	if m.downTotal > 0 {
		percent = float64(m.downCurrent) / float64(m.downTotal)
	}
	count := fmt.Sprintf("  %d/%d · %.0f%%", m.downCurrent, m.downTotal, percent*100)
	m.progress.SetWidth(max(1, min(60, m.reviewFrameInnerWidth()-lipgloss.Width(count))))

	lines := []string{
		m.progress.ViewAs(percent) + m.styles.primary.Render(count),
		"",
		rows,
	}
	if m.downFailed > 0 {
		lines = append(lines, "", m.styles.errorMsg.Render(
			fmt.Sprintf("%d failed so far", m.downFailed)))
	}
	return m.screen("Downloading images", m.spinner.View()+m.download.elapsed(), lipgloss.JoinVertical(lipgloss.Left, lines...), "esc cancel · ctrl+c quit")
}

// miniBar renders a width-cell ASCII progress bar for (written/total).
// When total is 0 or unknown, it renders an indeterminate spinner-ish bar.
func (m model) miniBar(written, total int64, width int) string {
	if total <= 0 {
		// Indeterminate: fill proportionally to written but cap at width,
		// so the user sees motion without a false percentage.
		fill := min(int(written/(1024*1024)), width) // 1 cell per MiB written
		return m.bar(fill, width)
	}
	if written > total {
		written = total
	}
	fill := min(int(float64(width)*float64(written)/float64(total)), width)
	return m.bar(fill, width)
}

// bar renders a width-cell progress bar with a gold fill on a faint track,
// bracketed in the faint tone so the bar recedes until it fills.
func (m model) bar(fill, width int) string {
	bracket := m.styles.faint
	filled := m.styles.selected.Render(strings.Repeat("━", fill))
	track := m.styles.faint.Render(strings.Repeat("─", width-fill))
	return bracket.Render("[") + filled + track + bracket.Render("]")
}

// byteLabel renders "written / total" (human-readable) or just "written"
// when total is unknown.
func (m model) byteLabel(written, total int64) string {
	if total > 0 {
		return m.styles.muted.Render(fmt.Sprintf("%s / %s", humanBytes(written), humanBytes(total)))
	}
	return m.styles.muted.Render(humanBytes(written))
}

// viewBundling renders the archive-assembly step, minutes long for big bundles.
// Esc is a no-op here; ctrl+c aborts the whole process.
func (m model) viewBundling() string {
	var written, total int64
	if m.bundling != nil {
		written, total = m.bundling.written.Load(), m.bundling.total.Load()
	}
	percent := 0.0
	if total > 0 {
		percent = float64(written) / float64(total)
	}
	size := "  " + humanBytes(written) + " / " + humanBytes(total)
	m.progress.SetWidth(max(1, min(60, m.reviewFrameInnerWidth()-lipgloss.Width(size))))
	return m.screen("Building the bundle",
		m.spinner.View()+m.bundling.elapsed()+" · "+plural(len(m.entries), "image"),
		m.progress.ViewAs(percent)+m.styles.primary.Render(size), "ctrl+c quit")
}

// viewDownloadReview lists the images that failed to download and the reasons,
// letting the user retry, continue, or go back to the list. Only a window of rows is drawn so
// a run with many failures stays navigable on a short terminal.
func (m model) viewDownloadReview() string {
	start, visible := m.failViewport()
	end := min(start+visible, len(m.failures))
	rowWidth := m.reviewRowWidth()

	var rows strings.Builder
	if start > 0 {
		rows.WriteString(m.styles.faint.Render(fmt.Sprintf("↑ %d more", start)))
		rows.WriteString("\n")
	}
	for index := start; index < end; index++ {
		f := m.failures[index]
		cursor := "  "
		if index == m.failCursor {
			cursor = "▸ "
		}
		line := cursor + truncateMiddle(f.Ref, rowWidth-2)
		if index == m.failCursor {
			line = m.styles.hover.Width(rowWidth).Render(line)
		} else {
			line = m.styles.primary.Render(line)
		}
		rows.WriteString(line)
		rows.WriteString("\n")
		rows.WriteString(m.styles.muted.Render("    " + truncateMiddle(f.Reason(), rowWidth-4)))
		if index < end-1 {
			rows.WriteString("\n")
		}
	}
	if end < len(m.failures) {
		rows.WriteString("\n")
		rows.WriteString(m.styles.faint.Render(fmt.Sprintf("↓ %d more", len(m.failures)-end)))
	}

	return m.failureScreen(rows.String())
}

// failureScreen frames the failure rows with the counts and help. When the
// row of the selected failure does not hold its whole error, that error is shown
// below.
func (m model) failureScreen(rows string) string {
	detail := ""
	if !m.compact() && m.failCursor >= 0 && m.failCursor < len(m.failures) {
		f := m.failures[m.failCursor]
		full := errLine(f.Err)
		if width := m.reviewFrameInnerWidth(); full != f.Reason() || lipgloss.Width(full) > width-4 {
			detail = "\n" + m.styles.muted.Width(width).Render(full)
		}
	}
	ok := m.styles.muted.Render(plural(len(m.entries), "image") + " downloaded")
	footer := "r retry · ? keys · esc back · q quit"
	if len(m.entries) > 0 {
		footer = fmt.Sprintf("r retry · c continue with %d · ? keys · esc back · q quit", len(m.entries))
	}

	parts := []string{
		m.styles.errorMsg.Render(plural(len(m.failures), "image") + " failed to download"),
		"",
		rows,
	}
	if detail != "" {
		parts = append(parts, detail)
	}
	parts = append(parts, "", ok)
	if m.status != "" {
		parts = append(parts, "", m.renderStatus())
	}
	return m.frame(lipgloss.JoinVertical(lipgloss.Left, parts...), m.renderHelp(footer))
}

// padRight pads s with spaces to a display width of w.
func padRight(s string, w int) string {
	return s + strings.Repeat(" ", max(0, w-lipgloss.Width(s)))
}

// humanBytes formats a byte count with a binary unit suffix, e.g. 1536 -> "1.5 KiB".
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// errLine renders an error as a single trimmed line for compact display.
func errLine(err error) string {
	if err == nil {
		return ""
	}
	return strings.ReplaceAll(err.Error(), "\n", " ")
}

// viewDone renders the success summary with image counts and next-step hints.
func (m model) viewDone() string {
	title := m.styles.success.Render("✓ Bundle created")
	if len(m.failures) > 0 {
		title = m.styles.errorMsg.Render("! Partial bundle created")
	}
	lines := []string{
		title,
		"",
		m.bundlePath,
	}
	if sizeHint := bundleSizeHint(m.bundlePath); sizeHint != "" {
		lines = append(lines, m.styles.muted.Render(sizeHint))
	}
	lines = append(lines, "")
	switch {
	case len(m.failures) > 0:
		lines = append(lines, m.styles.errorMsg.Render(fmt.Sprintf("%s · %d failed and missing", plural(len(m.entries), "image"), len(m.failures))))
	default:
		lines = append(lines, m.styles.muted.Render(plural(len(m.entries), "image")))
	}
	lines = append(lines,
		"",
		m.styles.muted.Render("Next (printed again when you quit, ready to copy):"),
	)
	for _, cmd := range nextCommands(m.bundlePath) {
		lines = append(lines, m.styles.muted.Render("  "+cmd))
	}
	return m.frame(lipgloss.JoinVertical(lipgloss.Left, lines...), m.renderHelp("ctrl+t themes · q quit"))
}

// nextCommands returns the commands to run on a finished bundle.
func nextCommands(path string) []string {
	return []string{
		"dockerdownloader verify " + shellArg(path),
		bundleExtractCmd(path) + " && ./load.sh",
	}
}

// exitSummary is printed once the alt screen is gone: it leaves the bundle path
// and the next commands in the terminal, unwrapped so they can be copied. It is
// empty when the run produced no bundle.
func (m model) exitSummary() string {
	if m.state != stateDone && (m.state != stateThemeMenu || m.themeMenuReturn != stateDone) {
		return ""
	}
	return fmt.Sprintf("Bundle created: %s\n\nNext:\n  %s\n", m.bundlePath, strings.Join(nextCommands(m.bundlePath), "\n  "))
}

// bundleExtractCmd returns a tar extract command matching the bundle codec
// (gzip .tar.gz vs zstd .tar.zst).
func bundleExtractCmd(path string) string {
	if strings.HasSuffix(path, ".tar.zst") {
		return fmt.Sprintf("tar --zstd -xf %s", shellArg(path))
	}
	return fmt.Sprintf("tar xzf %s", shellArg(path))
}

// shellArg quotes a path for safe copy-paste into a shell, but only when it
// contains characters that would otherwise split or expand. Clean paths stay
// bare so the common case reads cleanly. Single-quote wrapping prevents any
// expansion; an embedded single quote is escaped the POSIX way ('\”).
func shellArg(path string) string {
	if path == "" || !strings.ContainsAny(path, " \t\n\"'\\$`*?[]|&;<>(){}#~!") {
		return path
	}
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}

// bundleSizeHint returns a human-readable size for path, or empty if unavailable.
func bundleSizeHint(path string) string {
	if path == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return humanBytes(info.Size())
}

// viewPurge renders the work-dir cache as a selectable list so the user can
// reclaim disk by deleting individual cached image tarballs.
func (m model) viewPurge() string {
	var rows strings.Builder
	start, visible := m.cacheViewport()
	end := min(start+visible, len(m.cacheEntries))
	rowWidth := m.reviewRowWidth()
	if start > 0 {
		rows.WriteString(m.styles.faint.Render(fmt.Sprintf("↑ %d more", start)))
		rows.WriteString("\n")
	}
	// Pad the names so the sizes line up in a column.
	longest := 0
	for _, entry := range m.cacheEntries[start:end] {
		longest = max(longest, lipgloss.Width(entry.Name))
	}
	for i := start; i < end; i++ {
		entry := m.cacheEntries[i]
		cursor := "  "
		if i == m.cacheCursor {
			cursor = "▸ "
		}
		box := "[ ]"
		if m.cacheSelected[entry.TarPath] {
			box = "[x]"
		}
		meta := fmt.Sprintf("%10s", humanBytes(entry.Size))
		if d := shortDigest(entry.Digest); d != "" {
			meta += "  " + d
		}
		nameWidth := max(8, m.reviewFrameInnerWidth()-6-lipgloss.Width(meta)-2)
		name := padRight(truncateMiddle(entry.Name, nameWidth), min(longest, nameWidth))
		line := fmt.Sprintf("%s%s %s  %s", cursor, box, name, meta)
		switch {
		case i == m.cacheCursor:
			// Full-width soft wash so the hover bar spans the whole row.
			line = m.styles.hover.Width(rowWidth).Render(line)
		case m.cacheSelected[entry.TarPath]:
			line = fmt.Sprintf("%s%s %s  %s", cursor, m.styles.checked.Render(box), m.styles.primary.Render(name), m.styles.muted.Render(meta))
		default:
			line = m.styles.primary.Render(line)
		}
		rows.WriteString(line)
		if i < end-1 {
			rows.WriteString("\n")
		}
	}
	if end < len(m.cacheEntries) {
		rows.WriteString("\n")
		rows.WriteString(m.styles.faint.Render(fmt.Sprintf("↓ %d more", len(m.cacheEntries)-end)))
	}

	return m.purgeScreen(rows.String())
}

// purgeScreen frames the cache rows with the purge title and help.
func (m model) purgeScreen(rows string) string {
	title := "Cached images"
	subtitle := fmt.Sprintf("%d selected of %d · %s", m.countCacheSelected(), len(m.cacheEntries), m.pipeline.CacheDir())
	if m.compact() {
		subtitle = fmt.Sprintf("%d selected of %d", m.countCacheSelected(), len(m.cacheEntries))
		return m.screen(title, subtitle, rows, "enter purge · space toggle · ? keys · esc back")
	}
	body := lipgloss.JoinVertical(lipgloss.Left, rows, "",
		m.styles.muted.Render("Deleting a cached image frees disk; it is re-pulled on the next run."))
	return m.screen(title, subtitle, body,
		"enter purge · space toggle · A all · ? keys · esc back")
}

// viewPurgeConfirm asks the user to confirm deleting the selected cache
// entries, showing the count and total size that will be freed.
func (m model) viewPurgeConfirm() string {
	selected := m.selectedCacheEntries()
	_, visible := m.listViewport(len(selected), 0, m.chromeRows(model.purgeConfirmScreen), 1)
	lines := make([]string, 0, visible+1)
	for _, entry := range selected[:visible] {
		size := humanBytes(entry.Size)
		name := truncateMiddle(entry.Name, max(8, m.reviewFrameInnerWidth()-lipgloss.Width(size)-2))
		lines = append(lines, m.styles.primary.Render(name)+"  "+m.styles.muted.Render(size))
	}
	if hidden := len(selected) - visible; hidden > 0 {
		lines = append(lines, m.styles.faint.Render(fmt.Sprintf("↓ %d more", hidden)))
	}
	return m.purgeConfirmScreen(strings.Join(lines, "\n"))
}

// purgeConfirmScreen frames the entries about to be deleted with the question.
func (m model) purgeConfirmScreen(rows string) string {
	body := lipgloss.JoinVertical(lipgloss.Left,
		m.styles.errorMsg.Render(fmt.Sprintf("Delete %s, freeing %s?",
			plural(m.countCacheSelected(), "cached image"), humanBytes(m.selectedCacheBytes()))),
		"",
		rows,
	)
	subtitle := m.pipeline.CacheDir()
	if m.compact() {
		subtitle = ""
	}
	return m.screen("Confirm purge", subtitle, body, "y confirm · n cancel")
}

// shortDigest trims the "sha256:" prefix and shortens a digest for display.
func shortDigest(d string) string {
	if d == "" {
		return ""
	}
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		d = d[:12]
	}
	return d
}

// viewError renders the error screen with an optional step label.
func (m model) viewError() string {
	title := "Error"
	if m.errStep != "" {
		title = fmt.Sprintf("Error · %s", m.errStep)
	}
	lines := []string{m.styles.errorMsg.Render(title), ""}
	if m.err != nil {
		lines = append(lines, m.err.Error())
	}
	if m.status != "" {
		lines = append(lines, "", m.renderStatus())
	}
	help := "ctrl+t themes · q quit"
	if m.canRetryBundle() {
		help = "r retry bundle · " + help
	}
	return m.frame(lipgloss.JoinVertical(lipgloss.Left, lines...), m.renderHelp(help))
}

// viewThemeMenu renders the theme picker. Moving the cursor live-previews the
// palette; Enter keeps it, Esc restores the previous theme.
func (m model) viewThemeMenu() string {
	var rows strings.Builder
	for i, name := range themeMenuEntries() {
		marker := "  "
		line := fmt.Sprintf("%d  %s", i+1, name.label)
		if name.id == m.themeBeforeMenu {
			line += "  (was)"
		}
		if i == m.themeMenuCursor {
			marker = "▸ "
			rows.WriteString(m.styles.hover.Render(marker + line))
		} else if name.id == config.NormalizeTheme(m.cfg.Theme) {
			rows.WriteString(m.styles.selected.Render(marker + line))
		} else {
			rows.WriteString(m.styles.primary.Render(marker + line))
		}
		if i < len(config.ThemeMenu)-1 {
			rows.WriteString("\n")
		}
	}
	if m.compact() {
		return m.screen("Theme", "", rows.String(), "j/k move · enter apply · esc cancel")
	}
	preview := m.styles.muted.Render("preview: " + config.NormalizeTheme(m.cfg.Theme))
	body := lipgloss.JoinVertical(lipgloss.Left,
		rows.String(),
		"",
		preview,
	)
	return m.screen("Theme", "choose a palette (live preview)", body,
		"j/k move · 1-6 jump · enter apply · esc cancel")
}

// themeMenuEntry is one row in the theme picker.
type themeMenuEntry struct {
	id    string
	label string
}

// themeMenuEntries returns display labels for config.ThemeMenu in order.
func themeMenuEntries() []themeMenuEntry {
	labels := map[string]string{
		config.ThemeAuto:         "auto — follow terminal",
		config.ThemeLight:        "light — cream & bronze",
		config.ThemeDark:         "dark — slate & gold",
		config.ThemeHighContrast: "high-contrast — black & white",
		config.ThemeOcean:        "ocean — cool blue & cyan",
		config.ThemeMatrix:       "matrix — green on black",
	}
	out := make([]themeMenuEntry, 0, len(config.ThemeMenu))
	for _, id := range config.ThemeMenu {
		label := labels[id]
		if label == "" {
			label = id
		}
		out = append(out, themeMenuEntry{id: id, label: label})
	}
	return out
}

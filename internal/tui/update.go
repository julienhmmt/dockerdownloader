package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/julienhmmt/dockerdownloader/pkg/bundle"
	"github.com/julienhmmt/dockerdownloader/pkg/config"
	"github.com/julienhmmt/dockerdownloader/pkg/imagelist"
	"github.com/julienhmmt/dockerdownloader/pkg/pipeline"
)

// Update is the Bubble Tea message dispatcher.
func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch typed := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = typed.Width, typed.Height
		m.addInput.SetWidth(addInputWidth(m.reviewFrameInnerWidth()))
		return m, nil
	case tea.BackgroundColorMsg:
		// Always record host darkness; only auto applies it immediately.
		// (Named themes keep their fixed palette, but detection is stored so
		// switching back to auto does not use a stale preview value.)
		m.detectedIsDark = typed.IsDark()
		if config.ThemeIsForced(m.cfg.Theme) {
			return m, nil
		}
		m.applyTheme()
		m.bgKnown = true
		return m, nil
	case tea.KeyPressMsg:
		return m.handleKey(typed)
	case progressMsg:
		if m.state != stateDownloading {
			return m, nil
		}
		m.downCurrent, m.downTotal = max(m.downCurrent, typed.current), typed.total
		m.downFailed = max(m.downFailed, typed.failed)
		delete(m.imageProgress, typed.ref)
		return m, waitForActivity(m.activity)
	case byteProgressMsg:
		if m.state != stateDownloading {
			return m, nil
		}
		m.imageProgress[typed.ref] = imageProgress{written: typed.written, total: typed.total}
		return m, waitForActivity(m.activity)
	case downloadDoneMsg:
		// Ignore completion after the user cancelled download and left the screen.
		if m.state != stateDownloading {
			return m, nil
		}
		m.entries = sortEntries(append(m.entries, typed.entries...), m.runRefs)
		m.failures = typed.failures
		m.errStep = ""
		if len(typed.failures) == 0 {
			return m.startBundle()
		}
		m.state = stateDownloadReview
		m.failCursor, m.failOffset = 0, 0
		return m, nil
	case doneMsg:
		if m.state != stateBundling {
			return m, nil
		}
		m.bundlePath = typed.bundlePath
		m.state = stateDone
		m.errStep = ""
		return m, nil
	case errMsg:
		// Drop errors that arrive after cancel already left the busy state that
		// produced them (e.g. context.Canceled from a cancelled download).
		switch m.state {
		case stateDownloading, stateBundling:
			// Accept — still on the busy screen that issued the work.
		default:
			return m, nil
		}
		m.err = typed.err
		m.state = stateError
		return m, nil
	}
	return m.updateComponents(msg)
}

// updateComponents forwards a message to the focused sub-component and keeps
// the spinner animating while a download or a bundle build is running.
func (m model) updateComponents(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	cmds := make([]tea.Cmd, 0, 2)
	if m.state == stateDownloading || m.state == stateBundling {
		m.spinner, cmd = m.spinner.Update(msg)
		cmds = append(cmds, cmd)
	}
	if m.state == stateAddImage {
		m.addInput, cmd = m.addInput.Update(msg)
		cmds = append(cmds, cmd)
	}
	return m, tea.Batch(cmds...)
}

// handleKey routes key presses based on the active screen.
func (m model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "ctrl+c" {
		m.cancel()
		return m, tea.Quit
	}
	if msg.String() != m.quitArmed {
		m.quitArmed = ""
	}
	if msg.String() == "?" && len(helpKeys(m.state)) > 0 {
		m.openHelp()
		return m, nil
	}
	// Global theme menu — ctrl+t so it works even while typing in the
	// add-image field and never collides with single-letter bindings.
	// Re-pressing while already in the menu is a no-op (use Esc to cancel).
	if msg.String() == "ctrl+t" {
		if m.state == stateThemeMenu {
			return m, nil
		}
		// Do not interrupt in-flight busy work with a palette picker.
		if m.state == stateDownloading || m.state == stateBundling {
			return m, nil
		}
		m.openThemeMenu()
		return m, nil
	}
	switch m.state {
	case stateReview:
		return m.handleReviewKey(msg)
	case stateAddImage:
		return m.handleAddImageKey(msg)
	case stateDownloadReview:
		return m.handleDownloadReviewKey(msg)
	case stateThemeMenu:
		return m.handleThemeMenuKey(msg)
	case statePurge:
		return m.handlePurgeKey(msg)
	case statePurgeConfirm:
		return m.handlePurgeConfirmKey(msg)
	case stateHelp:
		switch msg.String() {
		case "esc", "q", "?", "enter":
			m.state = m.helpReturn
		}
		return m, nil
	case stateDownloading, stateBundling:
		return m.handleBusyKey(msg)
	case stateDone, stateError:
		return m.handleEndKey(msg)
	}
	return m.updateComponents(msg)
}

// handleThemeMenuKey navigates the theme picker: j/k or arrows move (with live
// preview), Enter confirms, Esc restores the prior theme.
func (m model) handleThemeMenuKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		return m, m.cancelThemeMenu()
	case "enter":
		return m, m.confirmThemeMenu()
	case "up", "k":
		if m.themeMenuCursor > 0 {
			m.themeMenuCursor--
			m.previewThemeAtCursor()
		}
		return m, nil
	case "down", "j":
		if m.themeMenuCursor < len(config.ThemeMenu)-1 {
			m.themeMenuCursor++
			m.previewThemeAtCursor()
		}
		return m, nil
	case "1", "2", "3", "4", "5", "6":
		// Digit jump: 1-based index into ThemeMenu.
		idx := int(msg.String()[0] - '1')
		if idx >= 0 && idx < len(config.ThemeMenu) {
			m.themeMenuCursor = idx
			m.previewThemeAtCursor()
		}
		return m, nil
	}
	return m, nil
}

// handleBusyKey cancels long-running ops without quitting the process.
// Esc is a no-op during bundling: ctrl+c quits and removes the unfinished archive.
func (m model) handleBusyKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if msg.String() != "esc" {
		return m.updateComponents(msg)
	}
	switch m.state {
	case stateDownloading:
		m.cancel()
		m.ctx, m.cancel = context.WithCancel(context.Background())
		// Give the next run a fresh channel: the cancelled goroutine still
		// holds the old one and may race a terminal send onto it, which the
		// next run's pump would otherwise consume as its own result.
		m.activity = make(chan tea.Msg, 16)
		m.imageProgress = map[string]imageProgress{}
		m.errStep = ""
		// The cancelled pass's results are dropped, so hand its refs back as
		// failures: otherwise they vanish and 'c' bundles without them. Images
		// it finished stay on disk and the next pass reuses them.
		m.failures = cancelledFailures(m.passRefs)
		m.failCursor, m.failOffset = 0, 0
		if len(m.entries) > 0 {
			m.state = stateDownloadReview
		} else {
			m.state = stateReview
		}
		return m, nil
	case stateBundling:
		return m, nil
	}
	return m, nil
}

// quit ends the program. When that would delete downloaded images that are not
// in a bundle yet, the first press only warns and the second one quits.
func (m model) quit(key string) (tea.Model, tea.Cmd) {
	if n := len(m.entries); n > 0 && m.session.TempWorkDir && m.state != stateDone && m.quitArmed != key {
		m.quitArmed = key
		m.setStatus(fmt.Sprintf("%s downloaded but not bundled will be lost. Press %s again to quit.", plural(n, "image"), key))
		return m, nil
	}
	m.cancel()
	return m, tea.Quit
}

// statusRefWidth caps an image reference quoted in a status line.
const statusRefWidth = 40

// plural renders a count with its noun: "1 image", "3 images".
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// handleReviewKey processes the image review checklist.
func (m model) handleReviewKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	m.clearStatus()
	switch msg.String() {
	case "esc":
		return m.quit("esc")
	case "up", "k":
		if m.reviewCursor > 0 {
			m.reviewCursor--
		}
	case "down", "j":
		if m.reviewCursor < len(m.reviewImages)-1 {
			m.reviewCursor++
		}
	case "pgup", "ctrl+u":
		_, visible := m.reviewViewport()
		m.reviewCursor -= visible
		if m.reviewCursor < 0 {
			m.reviewCursor = 0
		}
	case "pgdown", "ctrl+d":
		_, visible := m.reviewViewport()
		m.reviewCursor += visible
		if n := len(m.reviewImages); n > 0 && m.reviewCursor >= n {
			m.reviewCursor = n - 1
		}
	case "g", "home":
		m.reviewCursor = 0
	case "G", "end":
		if n := len(m.reviewImages); n > 0 {
			m.reviewCursor = n - 1
		}
	case "space":
		if len(m.reviewImages) > 0 {
			m.reviewImages[m.reviewCursor].Selected = !m.reviewImages[m.reviewCursor].Selected
		}
	case "A":
		selectAll := m.countSelected() != len(m.reviewImages)
		for index := range m.reviewImages {
			m.reviewImages[index].Selected = selectAll
		}
	case "a":
		m.addInput.SetValue("")
		m.addInput.Focus()
		m.state = stateAddImage
		return m, nil
	case "p":
		m.openPurge()
		return m, nil
	case "d":
		if len(m.reviewImages) > 0 {
			m.removed = &removedImage{image: m.reviewImages[m.reviewCursor], index: m.reviewCursor}
			m.setInfo(fmt.Sprintf("Removed %s for this run. Press u to undo.", truncateMiddle(m.removed.image.Ref, statusRefWidth)))
			m.reviewImages = slices.Delete(m.reviewImages, m.reviewCursor, m.reviewCursor+1)
			if m.reviewCursor >= len(m.reviewImages) && m.reviewCursor > 0 {
				m.reviewCursor--
			}
		}
	case "u":
		if m.removed != nil {
			m.reviewCursor = min(m.removed.index, len(m.reviewImages))
			m.reviewImages = slices.Insert(m.reviewImages, m.reviewCursor, m.removed.image)
			m.removed = nil
		}
	case "enter":
		// A bundle with no images has nothing to load or push, so refuse rather
		// than write a useless archive.
		if len(m.reviewImages) == 0 {
			m.setStatus("No images. Press a to add one, or list them in " + m.cfg.ImagesFile + ".")
			return m, nil
		}
		if m.countSelected() == 0 {
			m.setStatus("Select at least one image (space), or press a to add one.")
			return m, nil
		}
		if m.downloadStopping() {
			m.setStatus(stillStoppingStatus)
			return m, nil
		}
		session, err := m.startSession()
		if err != nil {
			m.err = err
			m.errStep = "work dir"
			m.state = stateError
			return m, nil
		}
		m.session = session
		m.entries = nil
		m.runRefs = selectedRefs(m.reviewImages)
		return m.startDownloadPass(m.runRefs)
	}
	m.ensureReviewCursorVisible()
	return m, nil
}

// stillStoppingStatus is shown when the user starts a pass while a cancelled
// one is still writing into the same work dir.
const stillStoppingStatus = "Still stopping the cancelled download, try again in a moment."

// startDownloadPass switches to the downloading screen and pulls refs.
func (m model) startDownloadPass(refs []string) (tea.Model, tea.Cmd) {
	m.passRefs = refs
	m.download = newWorkPass()
	m.failures = nil
	m.failCursor, m.failOffset = 0, 0
	m.imageProgress = map[string]imageProgress{}
	m.state = stateDownloading
	m.downCurrent, m.downTotal, m.downFailed = 0, len(refs), 0
	return m, tea.Batch(m.spinner.Tick, downloadCmd(m.ctx, m.pipeline, m.session, refs, m.activity, m.download))
}

// startBundle switches to the bundling screen and builds the archive from the
// downloaded entries; it is named partial when some images failed.
func (m model) startBundle() (tea.Model, tea.Cmd) {
	m.bundling = newWorkPass()
	m.state = stateBundling
	m.errStep = stepBundle
	return m, tea.Batch(m.spinner.Tick, bundleCmd(m.ctx, m.pipeline, m.entries, len(m.failures) > 0, m.bundling))
}

// stepBundle labels a failed bundle build on the error screen.
const stepBundle = "bundle"

// canRetryBundle reports whether the error screen can build the bundle again:
// the images are still on disk, so the user can fix the cause (a full disk, for
// example) without downloading them again.
func (m model) canRetryBundle() bool {
	return m.state == stateError && m.errStep == stepBundle && len(m.entries) > 0
}

// startSession returns the run's work directory, creating it on the first
// download and reusing it for retries.
func (m model) startSession() (pipeline.Session, error) {
	if m.session.WorkDir != "" {
		return m.session, nil
	}
	return m.pipeline.NewSession()
}

// handleDownloadReviewKey processes the post-download failures screen, where the
// user can retry failed images, continue with what downloaded, or abort.
func (m model) handleDownloadReviewKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	m.clearStatus()
	switch msg.String() {
	case "up", "k":
		if m.failCursor > 0 {
			m.failCursor--
		}
	case "down", "j":
		if m.failCursor < len(m.failures)-1 {
			m.failCursor++
		}
	case "pgup", "ctrl+u":
		_, visible := m.failViewport()
		m.failCursor -= visible
	case "pgdown", "ctrl+d":
		_, visible := m.failViewport()
		m.failCursor += visible
	case "g", "home":
		m.failCursor = 0
	case "G", "end":
		if n := len(m.failures); n > 0 {
			m.failCursor = n - 1
		}
	case "r":
		// An empty retry would finish with no failures and jump straight to
		// bundling, which the user did not ask for.
		if len(m.failures) == 0 {
			return m, nil
		}
		if m.downloadStopping() {
			m.setStatus(stillStoppingStatus)
			return m, nil
		}
		m.errStep = "download"
		return m.startDownloadPass(failureRefs(m.failures))
	case "c":
		if len(m.entries) == 0 {
			return m, nil
		}
		return m.startBundle()
	case "esc":
		// Back to the list, like esc everywhere else. The downloaded images stay
		// in the work dir and the next run reuses them.
		if n := len(m.entries); n > 0 {
			m.setInfo(fmt.Sprintf("%s already downloaded; the next download reuses what it can.", plural(n, "image")))
		}
		m.state = stateReview
		m.ensureReviewCursorVisible()
		return m, nil
	case "q":
		return m.quit("q")
	}
	m.ensureFailCursorVisible()
	return m, nil
}

// openPurge loads the work-dir cache into the purge screen. With no persistent
// work dir, or an empty cache, it reports via status and stays on review: a
// temporary work dir is removed on exit, so it has nothing to purge.
func (m *model) openPurge() {
	m.clearStatus()
	if m.pipeline.CacheDir() == "" {
		m.setInfo("No work_dir configured: temporary work dirs are removed on exit, so there is nothing to purge.")
		return
	}
	entries, err := m.pipeline.ListCache()
	if err != nil {
		m.setStatus("Cannot read cache: " + err.Error())
		return
	}
	m.cacheEntries = entries
	m.cacheSelected = map[string]bool{}
	m.cacheCursor, m.cacheOffset = 0, 0
	if len(entries) == 0 {
		m.setInfo("No cached images in " + m.pipeline.CacheDir() + ".")
		return
	}
	m.state = statePurge
}

// handlePurgeKey processes the cached-image purge list: space toggles an entry,
// A (or a) toggles all, enter asks for confirmation, esc returns to the review screen.
func (m model) handlePurgeKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	m.clearStatus()
	switch msg.String() {
	case "esc", "q":
		m.state = stateReview
		m.ensureReviewCursorVisible()
		return m, nil
	case "up", "k":
		if m.cacheCursor > 0 {
			m.cacheCursor--
		}
	case "down", "j":
		if m.cacheCursor < len(m.cacheEntries)-1 {
			m.cacheCursor++
		}
	case "pgup", "ctrl+u":
		_, visible := m.cacheViewport()
		m.cacheCursor -= visible
	case "pgdown", "ctrl+d":
		_, visible := m.cacheViewport()
		m.cacheCursor += visible
	case "g", "home":
		m.cacheCursor = 0
	case "G", "end":
		if n := len(m.cacheEntries); n > 0 {
			m.cacheCursor = n - 1
		}
	case "space":
		if len(m.cacheEntries) > 0 {
			path := m.cacheEntries[m.cacheCursor].TarPath
			m.cacheSelected[path] = !m.cacheSelected[path]
		}
	case "A", "a":
		selectAll := m.countCacheSelected() != len(m.cacheEntries)
		for _, entry := range m.cacheEntries {
			m.cacheSelected[entry.TarPath] = selectAll
		}
	case "enter":
		if m.countCacheSelected() == 0 {
			m.setStatus("Select at least one image (space).")
			return m, nil
		}
		m.state = statePurgeConfirm
		return m, nil
	}
	m.ensureCacheCursorVisible()
	return m, nil
}

// handlePurgeConfirmKey performs the purge on confirm and cancels otherwise.
func (m model) handlePurgeConfirmKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "enter":
		return m.performPurge(), nil
	case "n", "esc", "q":
		m.clearStatus()
		m.state = statePurge
		return m, nil
	}
	return m, nil
}

// performPurge deletes the selected cache entries, reloads the list, and
// reports what was freed via status. It stays on the purge screen (now showing
// the remaining entries), or returns to review once the cache is empty, rather
// than dropping to an error screen the user cannot act on.
func (m model) performPurge() model {
	removed, freed, err := m.pipeline.PurgeCache(m.selectedCacheEntries())
	entries, listErr := m.pipeline.ListCache()
	m.cacheEntries = entries
	m.cacheSelected = map[string]bool{}
	m.cacheCursor, m.cacheOffset = 0, 0
	m.state = statePurge
	switch {
	case err != nil:
		m.setStatus(fmt.Sprintf("Purged %s, freed %s, with errors: %v", plural(removed, "image"), humanBytes(freed), err))
	case listErr != nil:
		m.setStatus(fmt.Sprintf("Purged %s, freed %s; cannot reload cache: %v", plural(removed, "image"), humanBytes(freed), listErr))
	default:
		m.setInfo(fmt.Sprintf("Purged %s, freed %s.", plural(removed, "image"), humanBytes(freed)))
	}
	if len(entries) == 0 {
		m.state = stateReview
		m.ensureReviewCursorVisible()
	}
	return m
}

// selectedCacheEntries returns the cache entries marked for removal.
func (m model) selectedCacheEntries() []pipeline.CacheEntry {
	out := make([]pipeline.CacheEntry, 0, len(m.cacheEntries))
	for _, entry := range m.cacheEntries {
		if m.cacheSelected[entry.TarPath] {
			out = append(out, entry)
		}
	}
	return out
}

// countCacheSelected returns the number of cache entries marked for removal.
func (m model) countCacheSelected() int {
	count := 0
	for _, entry := range m.cacheEntries {
		if m.cacheSelected[entry.TarPath] {
			count++
		}
	}
	return count
}

// selectedCacheBytes returns the total size of the selected cache entries.
func (m model) selectedCacheBytes() int64 {
	var total int64
	for _, entry := range m.cacheEntries {
		if m.cacheSelected[entry.TarPath] {
			total += entry.Size
		}
	}
	return total
}

// handleAddImageKey processes the add-custom-image input.
func (m model) handleAddImageKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "enter":
		ref := strings.TrimSpace(m.addInput.Value())
		if ref == "" {
			m.addInput.Blur()
			m.clearStatus()
			m.state = stateReview
			m.ensureReviewCursorVisible()
			return m, nil
		}
		if !imagelist.ValidRef(ref) {
			// Stay on add screen so the user can edit; do not abort review.
			m.setStatus("Invalid image reference. Expected registry/repo:tag, for example nginx:1.27.")
			return m, nil
		}
		for _, img := range m.reviewImages {
			if imagelist.PullRef(img.Ref) == imagelist.PullRef(ref) {
				m.setStatus(img.Ref + " is already in the list.")
				return m, nil
			}
		}
		if err := imagelist.ValidateDest(append(m.reviewImages, imagelist.Image{Ref: ref}), m.cfg.RegistryPrefix); err != nil {
			m.setStatus(err.Error())
			return m, nil
		}
		m.reviewImages = append(m.reviewImages, imagelist.Image{Ref: ref, Selected: true})
		m.reviewCursor = len(m.reviewImages) - 1
		m.removed = nil // it could now be a duplicate
		m.addInput.Blur()
		m.setInfo(fmt.Sprintf("Added %s for this run; %s is not changed.", truncateMiddle(ref, statusRefWidth), m.cfg.ImagesFile))
		m.state = stateReview
		m.ensureReviewCursorVisible()
		return m, nil
	case "esc":
		m.addInput.Blur()
		m.clearStatus()
		m.state = stateReview
		m.ensureReviewCursorVisible()
		return m, nil
	}
	return m.updateComponents(msg)
}

// handleEndKey processes the terminal done/error screens.
func (m model) handleEndKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "r":
		if m.canRetryBundle() {
			m.clearStatus()
			return m.startBundle()
		}
	case "q", "esc", "enter":
		m.clearStatus()
		return m.quit(msg.String())
	}
	return m, nil
}

// selectedRefs returns the references of the images marked for inclusion.
func selectedRefs(imgs []imagelist.Image) []string {
	refs := make([]string, 0, len(imgs))
	for _, img := range imgs {
		if img.Selected {
			refs = append(refs, img.Ref)
		}
	}
	return refs
}

// sortEntries orders entries like refs, so images recovered by a retry keep
// their place in the list. Entries missing from refs go last.
func sortEntries(entries []bundle.ImageEntry, refs []string) []bundle.ImageEntry {
	rank := make(map[string]int, len(refs))
	for i, ref := range refs {
		rank[ref] = i
	}
	position := func(e bundle.ImageEntry) int {
		if i, ok := rank[e.SourceRef]; ok {
			return i
		}
		return len(refs)
	}
	slices.SortStableFunc(entries, func(a, b bundle.ImageEntry) int { return position(a) - position(b) })
	return entries
}

// failureRefs returns the references of the given failures.
func failureRefs(failures []pipeline.ImageFailure) []string {
	refs := make([]string, 0, len(failures))
	for _, f := range failures {
		refs = append(refs, f.Ref)
	}
	return refs
}

// cancelledFailures marks every ref of a cancelled pass as failed.
func cancelledFailures(refs []string) []pipeline.ImageFailure {
	failures := make([]pipeline.ImageFailure, 0, len(refs))
	for _, ref := range refs {
		failures = append(failures, pipeline.ImageFailure{Ref: ref, Err: context.Canceled})
	}
	return failures
}

// countSelected returns the number of selected images.
func (m model) countSelected() int {
	count := 0
	for _, img := range m.reviewImages {
		if img.Selected {
			count++
		}
	}
	return count
}

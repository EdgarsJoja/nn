package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type editorMode string

const (
	modeEditor  editorMode = "editor"
	modeSidebar editorMode = "sidebar"
)

type inputKind string

const (
	inputNone    inputKind = ""
	inputSave    inputKind = "save"
	inputOpen    inputKind = "open"
	inputNew     inputKind = "new"
	inputGoto    inputKind = "goto"
	inputConfirm inputKind = "confirm"
	inputSearch  inputKind = "search"
	inputFilter  inputKind = "filter"
)

const msgDuration = 4 * time.Second

type tabHit struct{ x0, x1, idx int }

type Editor struct {
	app   *tview.Application
	pages *tview.Pages

	// Active tab state, synced with openFiles[activeTab] by
	// saveCurrentTab / restoreTab.
	buffer    []string
	cursor    Point
	offset    Point
	selection Selection
	filename  string
	modified  bool

	clipboard string
	wantX     int // preferred display column for vertical movement
	haveWantX bool

	editorBox  *editorView
	statusBox  *tview.Box
	sidebar    *tview.Box
	inputField *tview.InputField
	mainFlex   *tview.Flex

	showHelp   bool
	helpLines  []string
	helpOffset int

	sidebarDir      string // always absolute
	sidebarFiles    []string
	sidebarIdx      int
	sidebarOff      int
	showSidebar     bool
	sidebarWidth    int
	hideDotfiles    bool
	sidebarFilter   string
	sidebarAllFiles []string
	sidebarDirIdx   map[string]int

	initialDir string

	mode           editorMode
	inputMode      inputKind
	pendingConfirm func()

	message  string
	msgUntil time.Time
	msgTimer *time.Timer

	themeIdx  int
	openFiles []*FileTab
	activeTab int
	tabOffset int
	tabHits   []tabHit

	mouseDrag        bool
	mouseX, mouseY   int
	lastSidebarClick time.Time

	searchQuery   string
	searchMatches []Point
	searchIdx     int
	searchOrigin  Point

	git        *gitInfo
	gitBusy    bool
	gitPending bool
	gitDirty   bool // recompute line stats on next draw

	reparseTimer *time.Timer

	fuzzyResults        []fuzzyResult
	fuzzyIdx            int
	fuzzyOff            int
	showFuzzy           bool
	fuzzyFiles          []fuzzyFileInfo
	fuzzyScanning       bool
	fuzzyQuery          string
	fuzzyPrevQuery      string
	fuzzyPrevCandidates []int

	textSearchResults []TextSearchResult
	textSearchIdx     int
	textSearchOff     int
	textSearchHOff    int
	textSearchHOffIdx int // result textSearchHOff was computed for
	showTextSearch    bool
	textSearchQuery   string
	textSearchFiles   []textFile
	textSearchLoading bool
	textSearchGen     int
	textSearchTimer   *time.Timer

	showThemePicker    bool
	themePickerIdx     int
	themePickerOff     int
	themePickerPrevIdx int

	showDiff  bool
	diffHunks []diffHunk
	diffLines []diffLine
	diffIdx   int
	diffOff   int
}

// editorView is the text area widget. It embeds a Box and adds bracketed
// paste support.
type editorView struct {
	*tview.Box
	e *Editor
}

func (v *editorView) PasteHandler() func(string, func(tview.Primitive)) {
	return func(text string, _ func(tview.Primitive)) {
		v.e.handlePaste(text)
	}
}

func (e *Editor) handlePaste(text string) {
	firstLine, _, _ := strings.Cut(strings.ReplaceAll(text, "\r", "\n"), "\n")
	switch {
	case e.showFuzzy:
		e.fuzzyQuery += firstLine
		e.updateFuzzy(e.fuzzyQuery)
	case e.showTextSearch:
		e.textSearchQuery += firstLine
		e.debounceTextSearch()
	case e.showThemePicker, e.showDiff, e.showHelp:
	default:
		e.pasteText(text)
		e.scrollCursor()
	}
}

func (e *Editor) msg(text string) {
	e.message = text
	e.msgUntil = time.Now().Add(msgDuration)
	if e.msgTimer != nil {
		e.msgTimer.Stop()
	}
	if text != "" {
		// Redraw once the message expires so it disappears.
		e.msgTimer = time.AfterFunc(msgDuration+50*time.Millisecond, func() {
			e.app.QueueUpdateDraw(func() {})
		})
	}
}

func (e *Editor) screenSize() (int, int) {
	_, _, w, h := e.pages.GetRect()
	return w, h
}

// ---------------------------------------------------------------------------
// Mode, focus and the input line

func (e *Editor) setMode(m editorMode) {
	if m == modeSidebar && !e.showSidebar {
		m = modeEditor
	}
	e.mode = m
	if e.inputMode != inputNone {
		return // keep focus on the input field
	}
	if m == modeSidebar {
		e.app.SetFocus(e.sidebar)
	} else {
		e.app.SetFocus(e.editorBox)
	}
}

func (e *Editor) showInput(mode inputKind, prompt string) {
	if e.inputMode == inputNone {
		e.mainFlex.RemoveItem(e.statusBox)
		e.mainFlex.AddItem(e.inputField, 1, 0, true)
	}
	e.inputMode = mode
	e.inputField.SetLabel(prompt)
	e.inputField.SetText("")
	e.app.SetFocus(e.inputField)
}

// hideInput swaps the input field back for the status bar and refocuses.
func (e *Editor) hideInput() {
	if e.inputMode == inputNone {
		return
	}
	e.inputMode = inputNone
	e.mainFlex.RemoveItem(e.inputField)
	e.mainFlex.AddItem(e.statusBox, 1, 0, false)
	e.setMode(e.mode)
}

// confirm asks a y/n question and runs fn on "y".
func (e *Editor) confirm(prompt string, fn func()) {
	e.pendingConfirm = fn
	e.showInput(inputConfirm, prompt+" (y/n) ")
}

func (e *Editor) submitInput() {
	val := e.inputField.GetText()
	mode := e.inputMode
	e.hideInput()

	switch mode {
	case inputSave:
		e.saveAs(val)
	case inputOpen:
		if strings.TrimSpace(val) != "" && e.loadFile(e.resolvePath(val)) {
			e.setMode(modeEditor)
		}
	case inputNew:
		e.createNew(val)
	case inputGoto:
		n, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || n < 1 || n > len(e.buffer) {
			e.msg("invalid line number")
			break
		}
		e.selection = Selection{}
		e.cursor = Point{X: 0, Y: n - 1}
		e.centerOnCursor()
	case inputConfirm:
		fn := e.pendingConfirm
		e.pendingConfirm = nil
		if fn != nil && strings.EqualFold(strings.TrimSpace(val), "y") {
			fn()
		}
	}
}

func (e *Editor) cancelInput() {
	switch e.inputMode {
	case inputNone:
		return
	case inputSearch:
		e.clearSearch()
		e.cursor = e.searchOrigin
		e.cursorInBounds()
		e.scrollCursor()
	case inputFilter:
		e.clearSidebarFilter()
	case inputConfirm:
		e.pendingConfirm = nil
	}
	e.hideInput()
}

// resolvePath interprets a user-typed path relative to the sidebar directory.
func (e *Editor) resolvePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[1:])
		}
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(e.sidebarDir, p)
}

// displayPath shortens a path for display: relative to the start directory
// when inside it, otherwise with the home directory abbreviated.
func (e *Editor) displayPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if rel, err := filepath.Rel(e.initialDir, abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return rel
	}
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(abs, home+string(filepath.Separator)) {
		return "~" + abs[len(home):]
	}
	return abs
}

// ---------------------------------------------------------------------------
// Commands

func (e *Editor) cmdSave() {
	if e.filename == "" {
		e.showInput(inputSave, "save as: ")
		return
	}
	if e.saveFile(e.filename) {
		e.afterSave()
	}
}

func (e *Editor) afterSave() {
	e.refreshDir()
	e.refreshGit()
}

func (e *Editor) saveAs(val string) {
	if strings.TrimSpace(val) == "" {
		e.msg("not saved: no file name")
		return
	}
	path := e.resolvePath(val)
	abs, _ := filepath.Abs(path)
	save := func() {
		if e.saveFile(path) {
			e.afterSave()
		}
	}
	if _, err := os.Stat(path); err == nil && abs != e.activeFile().filepath {
		e.confirm("overwrite "+filepath.Base(path)+"?", save)
		return
	}
	save()
}

func (e *Editor) createNew(val string) {
	name := strings.TrimSpace(val)
	if name == "" {
		e.msg("no file name given")
		return
	}
	path := e.resolvePath(name)
	if strings.HasSuffix(name, "/") {
		if err := os.MkdirAll(path, 0o755); err != nil {
			e.msg("error: " + err.Error())
			return
		}
		e.refreshDir()
		e.msg("created directory " + e.displayPath(path))
		return
	}
	if fi, err := os.Stat(path); err == nil {
		if fi.IsDir() {
			e.msg("error: " + filepath.Base(path) + " is a directory")
			return
		}
		if e.loadFile(path) {
			e.setMode(modeEditor)
			e.msg("file exists, opened " + filepath.Base(path))
		}
		return
	}
	abs, _ := filepath.Abs(path)
	e.openTab(&FileTab{filename: path, filepath: abs, buffer: []string{""}})
	e.setMode(modeEditor)
	e.refreshGitTab()
	e.msg("new file: " + e.displayPath(path) + " (unsaved)")
}

func (e *Editor) cmdOpen() { e.showInput(inputOpen, "open: ") }
func (e *Editor) cmdNew()  { e.showInput(inputNew, "new file (end with / for a directory): ") }

func (e *Editor) cmdQuit() {
	e.saveCurrentTab()
	n := 0
	for _, t := range e.openFiles {
		if t.modified {
			n++
		}
	}
	if n > 0 {
		e.confirm(fmt.Sprintf("%d unsaved file(s), quit anyway?", n), e.app.Stop)
		return
	}
	e.app.Stop()
}

func (e *Editor) cmdHelp() {
	e.showHelp = !e.showHelp
	if e.showHelp {
		e.helpOffset = 0
	}
}

func (e *Editor) cmdRevealInSidebar() {
	p := e.activeFile().path()
	if p == "" {
		return
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return
	}
	e.sidebarFilter = ""
	e.changeSidebarDir(filepath.Dir(abs))
	for i, name := range e.sidebarFiles {
		if name == filepath.Base(abs) {
			e.sidebarIdx = i
			break
		}
	}
	if !e.showSidebar {
		e.showSidebar = true
		e.rebuildLayout()
	}
	e.setMode(modeSidebar)
	e.ensureSidebarVisible()
	e.msg("revealed in sidebar")
}

func (e *Editor) toggleSidebar() {
	switch {
	case !e.showSidebar:
		e.showSidebar = true
		e.rebuildLayout()
		e.setMode(modeSidebar)
	case e.mode == modeSidebar:
		e.showSidebar = false
		e.rebuildLayout()
		e.setMode(modeEditor)
	default:
		e.setMode(modeSidebar)
	}
}

func (e *Editor) toggleDotfiles() {
	e.hideDotfiles = !e.hideDotfiles
	e.refreshDir()
	e.saveSettings()
	if e.hideDotfiles {
		e.msg("dotfiles hidden")
	} else {
		e.msg("dotfiles shown")
	}
}

// ---------------------------------------------------------------------------
// Theme picker

func (e *Editor) cmdThemePicker() {
	e.cancelInput()
	e.themePickerIdx = e.themeIdx
	e.themePickerOff = 0
	e.themePickerPrevIdx = e.themeIdx
	e.showThemePicker = true
	e.setMode(modeEditor)
}

func (e *Editor) themePickerMove(delta int) {
	listMove(&e.themePickerIdx, &e.themePickerOff, delta, len(themes), e.themePickerRowCount())
	e.applyTheme(e.themePickerIdx)
}

func (e *Editor) themePickerRowCount() int {
	_, h := e.screenSize()
	return max(3, min(len(themes), h-6))
}

func (e *Editor) applyTheme(idx int) {
	applyTheme(themes[idx])
	e.editorBox.SetBackgroundColor(colBase)
	e.sidebar.SetBackgroundColor(colMantle)
	e.statusBox.SetBackgroundColor(colSurface1)
	e.inputField.SetFieldBackgroundColor(colSurface0)
	e.inputField.SetLabelColor(colGreen)
	e.inputField.SetFieldTextColor(colText)
	e.inputField.SetBackgroundColor(colSurface1)
}

func (e *Editor) themePickerConfirm() {
	e.themeIdx = e.themePickerIdx
	e.showThemePicker = false
	e.saveSettings()
	e.msg("theme: " + themes[e.themeIdx].Name)
}

func (e *Editor) themePickerCancel() {
	e.themeIdx = e.themePickerPrevIdx
	e.applyTheme(e.themeIdx)
	e.showThemePicker = false
}

// ---------------------------------------------------------------------------
// Sidebar

func (e *Editor) updateFileFilter(query string) {
	e.sidebarFilter = query
	if query == "" {
		e.sidebarFiles = e.sidebarAllFiles
	} else {
		lower := strings.ToLower(query)
		e.sidebarFiles = nil
		for _, f := range e.sidebarAllFiles {
			if strings.Contains(strings.ToLower(f), lower) {
				e.sidebarFiles = append(e.sidebarFiles, f)
			}
		}
	}
	if e.sidebarIdx >= len(e.sidebarFiles) {
		e.sidebarIdx = 0
	}
	e.sidebarOff = 0
}

// clearSidebarFilter removes the filter and keeps the selected entry selected.
func (e *Editor) clearSidebarFilter() {
	selected := ""
	if e.sidebarIdx >= 0 && e.sidebarIdx < len(e.sidebarFiles) {
		selected = e.sidebarFiles[e.sidebarIdx]
	}
	e.sidebarFilter = ""
	e.sidebarFiles = e.sidebarAllFiles
	e.sidebarIdx = 0
	for i, name := range e.sidebarFiles {
		if name == selected {
			e.sidebarIdx = i
			break
		}
	}
	e.ensureSidebarVisible()
}

func (e *Editor) refreshDir() {
	entries, err := os.ReadDir(e.sidebarDir)
	if err != nil {
		e.msg("error: " + err.Error())
		return
	}
	var dirs, files []string
	for _, entry := range entries {
		name := entry.Name()
		if e.hideDotfiles && strings.HasPrefix(name, ".") {
			continue
		}
		if entry.IsDir() {
			dirs = append(dirs, name+"/")
		} else {
			files = append(files, name)
		}
	}
	sort.Strings(dirs)
	sort.Strings(files)
	e.sidebarAllFiles = append([]string{"../"}, dirs...)
	e.sidebarAllFiles = append(e.sidebarAllFiles, files...)
	if e.sidebarFilter != "" {
		e.updateFileFilter(e.sidebarFilter)
	} else {
		e.sidebarFiles = e.sidebarAllFiles
	}
	if e.sidebarIdx >= len(e.sidebarFiles) {
		e.sidebarIdx = 0
	}
}

// changeSidebarDir shows dir in the sidebar, restoring the selection last
// used there. Going up selects the directory we came from.
func (e *Editor) changeSidebarDir(dir string) {
	prev := e.sidebarDir
	e.sidebarDirIdx[prev] = e.sidebarIdx
	e.sidebarDir = dir
	e.sidebarOff = 0
	saved, ok := e.sidebarDirIdx[dir]
	e.sidebarIdx = saved
	e.refreshDir()
	if !ok {
		e.sidebarIdx = 0
		if filepath.Dir(prev) == dir {
			for i, name := range e.sidebarFiles {
				if name == filepath.Base(prev)+"/" {
					e.sidebarIdx = i
					break
				}
			}
		} else if len(e.sidebarFiles) > 1 {
			e.sidebarIdx = 1 // skip "../"
		}
	}
	e.ensureSidebarVisible()
}

func (e *Editor) ensureSidebarVisible() {
	rows := max(1, e.getSidebarHeight())
	if e.sidebarIdx < e.sidebarOff {
		e.sidebarOff = e.sidebarIdx
	}
	if e.sidebarIdx >= e.sidebarOff+rows {
		e.sidebarOff = e.sidebarIdx - rows + 1
	}
}

func (e *Editor) onSidebarSelectItem(idx int) {
	if idx < 0 || idx >= len(e.sidebarFiles) {
		return
	}
	p := filepath.Join(e.sidebarDir, e.sidebarFiles[idx])
	if info, err := os.Stat(p); err == nil && info.IsDir() {
		e.changeSidebarDir(p)
		return
	}
	if e.loadFile(p) {
		e.setMode(modeEditor)
	}
}

func (e *Editor) deleteSidebarFile() {
	if e.sidebarIdx < 0 || e.sidebarIdx >= len(e.sidebarFiles) {
		return
	}
	name := e.sidebarFiles[e.sidebarIdx]
	if name == "../" {
		e.msg("cannot delete the parent directory entry")
		return
	}
	p := filepath.Join(e.sidebarDir, name)
	prompt := "delete " + name + "?"
	if strings.HasSuffix(name, "/") {
		prompt = "delete directory " + name + " and everything in it?"
	}
	e.confirm(prompt, func() {
		if err := os.RemoveAll(p); err != nil {
			e.msg("error: " + err.Error())
		} else {
			e.msg("deleted " + name)
		}
		e.refreshDir()
		e.refreshGit()
	})
}

func (e *Editor) getSidebarHeight() int {
	_, _, _, height := e.sidebar.GetRect()
	return height - 1
}

// ---------------------------------------------------------------------------
// Cursor and scrolling

func (e *Editor) lineLen(y int) int {
	if y < 0 || y >= len(e.buffer) {
		return 0
	}
	return len([]rune(e.buffer[y]))
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (e *Editor) cursorInBounds() {
	e.cursor.Y = clamp(e.cursor.Y, 0, len(e.buffer)-1)
	e.cursor.X = clamp(e.cursor.X, 0, e.lineLen(e.cursor.Y))
}

func (e *Editor) maxLineNumW() int {
	return max(2, len(strconv.Itoa(len(e.buffer))))
}

// gutterWidth is the width of the git marker + line number column.
func (e *Editor) gutterWidth() int {
	return e.maxLineNumW() + 3
}

// textOrigin returns the screen position of the first text column and the
// first content row of the editor.
func (e *Editor) textOrigin() (int, int) {
	x, y, _, _ := e.editorBox.GetRect()
	if e.showSidebar {
		x++ // one column gap after the sidebar
	}
	return x + e.gutterWidth(), y + 1 // below the tab bar
}

// textArea returns the size of the visible text area.
func (e *Editor) textArea() (int, int) {
	x, y, width, height := e.editorBox.GetRect()
	tx, ty := e.textOrigin()
	return max(1, width-(tx-x)), max(1, height-(ty-y))
}

func (e *Editor) scrollCursor() {
	tw, th := e.textArea()
	if e.cursor.Y < e.offset.Y {
		e.offset.Y = e.cursor.Y
	}
	if e.cursor.Y >= e.offset.Y+th {
		e.offset.Y = e.cursor.Y - th + 1
	}
	line := []rune(e.buffer[e.cursor.Y])
	cursorDisp := bufToDisp(line, e.cursor.X)
	offsetDisp := bufToDisp(line, e.offset.X)
	if cursorDisp < offsetDisp {
		e.offset.X = e.cursor.X
	} else if cursorDisp >= offsetDisp+tw {
		e.offset.X = dispToBuf(line, cursorDisp-tw+1)
	}
}

func (e *Editor) centerOnCursor() {
	e.cursorInBounds()
	tw, th := e.textArea()
	e.offset.Y = max(0, e.cursor.Y-th/2)
	line := []rune(e.buffer[e.cursor.Y])
	e.offset.X = dispToBuf(line, max(0, bufToDisp(line, e.cursor.X)-tw/2))
}

// screenToBuffer converts a screen position inside the editor to a buffer
// position, clamped to the buffer.
func (e *Editor) screenToBuffer(sx, sy int) Point {
	tx, ty := e.textOrigin()
	y := clamp(e.offset.Y+sy-ty, 0, len(e.buffer)-1)
	line := []rune(e.buffer[y])
	col := max(0, sx-tx+bufToDisp(line, e.offset.X))
	return Point{X: dispToBuf(line, col), Y: y}
}

// ---------------------------------------------------------------------------
// Mouse

func inRect(p tview.Primitive, x, y int) bool {
	rx, ry, rw, rh := p.GetRect()
	return x >= rx && x < rx+rw && y >= ry && y < ry+rh
}

func (e *Editor) handleMouse(event *tcell.EventMouse, action tview.MouseAction) (*tcell.EventMouse, tview.MouseAction) {
	// tview derives several actions from one terminal event and passes the
	// event returned by the previous capture call (nil once consumed), so
	// remember the position.
	if event != nil {
		e.mouseX, e.mouseY = event.Position()
	}
	x, y := e.mouseX, e.mouseY
	if action == tview.MouseLeftUp {
		e.mouseDrag = false
	}

	dir := 0
	switch action {
	case tview.MouseScrollUp:
		dir = -1
	case tview.MouseScrollDown:
		dir = 1
	}

	switch {
	case e.showFuzzy:
		e.fuzzyMove(dir)
	case e.showTextSearch:
		e.textSearchMove(dir)
	case e.showThemePicker:
		if dir != 0 {
			e.themePickerMove(dir)
		}
	case e.showDiff:
		if dir < 0 {
			e.diffUp()
		} else if dir > 0 {
			e.diffDown()
		}
	case e.showHelp:
		e.helpOffset = max(0, e.helpOffset+3*dir)
	case e.inputMode != inputNone:
		if event != nil && inRect(e.inputField, x, y) {
			return event, action
		}
	case e.showSidebar && inRect(e.sidebar, x, y) && !e.mouseDrag:
		e.handleSidebarMouse(action, y, dir)
	case inRect(e.editorBox, x, y) || e.mouseDrag:
		e.handleEditorMouse(action, x, y, dir)
	}
	return nil, 0
}

func (e *Editor) handleSidebarMouse(action tview.MouseAction, y, dir int) {
	_, sy, _, _ := e.sidebar.GetRect()
	if dir != 0 {
		maxOff := max(0, len(e.sidebarFiles)-e.getSidebarHeight())
		e.sidebarOff = clamp(e.sidebarOff+3*dir, 0, maxOff)
		return
	}
	// Click actions are not generated once the capture consumes an event,
	// so detect double clicks here.
	if action != tview.MouseLeftDown {
		return
	}
	e.setMode(modeSidebar)
	idx := e.sidebarOff + y - sy - 1
	if y == sy || idx >= len(e.sidebarFiles) {
		return
	}
	double := idx == e.sidebarIdx && time.Since(e.lastSidebarClick) < tview.DoubleClickInterval
	e.sidebarIdx = idx
	e.lastSidebarClick = time.Now()
	if double {
		e.lastSidebarClick = time.Time{}
		e.onSidebarSelectItem(idx)
	}
}

func (e *Editor) handleEditorMouse(action tview.MouseAction, x, y, dir int) {
	if dir != 0 {
		e.offset.Y = clamp(e.offset.Y+3*dir, 0, max(0, len(e.buffer)-1))
		return
	}
	_, ey, _, _ := e.editorBox.GetRect()
	switch action {
	case tview.MouseLeftDown:
		e.setMode(modeEditor)
		if y == ey {
			for _, h := range e.tabHits {
				if x >= h.x0 && x < h.x1 {
					e.switchToTab(h.idx)
					break
				}
			}
			return
		}
		e.breakUndoGroup()
		e.haveWantX = false
		e.cursor = e.screenToBuffer(x, y)
		e.selection = Selection{Start: e.cursor, End: e.cursor}
		e.mouseDrag = true
	case tview.MouseMove:
		if !e.mouseDrag {
			return
		}
		e.cursor = e.screenToBuffer(x, y)
		e.selection.End = e.cursor
		e.selection.Active = e.selection.End != e.selection.Start
		e.scrollCursor()
	}
}

// ---------------------------------------------------------------------------
// Settings

func settingsPath() (string, error) {
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cfgDir, "nn", "settings.json"), nil
}

type settings struct {
	Theme        string `json:"theme"`
	HideDotfiles bool   `json:"hide_dotfiles"`
	SidebarWidth int    `json:"sidebar_width"`
}

func (e *Editor) saveSettings() {
	path, err := settingsPath()
	if err != nil {
		return
	}
	s := settings{
		Theme:        themes[e.themeIdx].Name,
		HideDotfiles: e.hideDotfiles,
		SidebarWidth: e.sidebarWidth,
	}
	data, err := json.Marshal(s)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	os.WriteFile(path, data, 0o644)
}

func (e *Editor) loadSettings() {
	path, err := settingsPath()
	if err != nil {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var s settings
	if err := json.Unmarshal(data, &s); err != nil {
		return
	}
	e.hideDotfiles = s.HideDotfiles
	if s.SidebarWidth >= 15 {
		e.sidebarWidth = min(s.SidebarWidth, 60)
	}
	for i, t := range themes {
		if t.Name == s.Theme {
			e.themeIdx = i
			return
		}
	}
}

func (e *Editor) resizeSidebar(delta int) {
	if !e.showSidebar {
		return
	}
	e.sidebarWidth = clamp(e.sidebarWidth+delta*3, 15, 60)
	e.rebuildLayout()
	e.saveSettings()
}

// ---------------------------------------------------------------------------
// Setup

func (e *Editor) Init() {
	e.app = tview.NewApplication()
	e.app.EnableMouse(true)
	e.app.EnablePaste(true)
	e.app.SetInputCapture(e.handleGlobalKey)
	e.app.SetMouseCapture(e.handleMouse)

	e.buffer = []string{""}
	e.mode = modeEditor
	e.showSidebar = true
	e.sidebarWidth = 28
	e.hideDotfiles = true
	e.sidebarDirIdx = map[string]int{}
	if wd, err := os.Getwd(); err == nil {
		e.initialDir = wd
	} else {
		e.initialDir, _ = filepath.Abs(".")
	}
	e.sidebarDir = e.initialDir
	e.loadSettings()
	e.openFiles = []*FileTab{newTab()}
	applyTheme(themes[e.themeIdx])

	e.makeWidgets()
	e.refreshDir()
	e.buildLayout()
	e.app.SetRoot(e.pages, true)
	e.refreshGit()
}

func (e *Editor) makeWidgets() {
	e.editorBox = &editorView{Box: tview.NewBox(), e: e}
	e.editorBox.SetDrawFunc(e.drawEditor)
	e.editorBox.SetInputCapture(e.handleEditorKey)

	e.sidebar = tview.NewBox()
	e.sidebar.SetDrawFunc(e.drawSidebar)
	e.sidebar.SetInputCapture(e.handleSidebarKey)

	e.statusBox = tview.NewBox()
	e.statusBox.SetDrawFunc(func(screen tcell.Screen, x, y, width, height int) (int, int, int, int) {
		e.drawStatusBar(screen, x, y, width)
		return x, y, width, height
	})

	e.inputField = tview.NewInputField()
	e.inputField.SetInputCapture(e.handleInputKey)
	e.inputField.SetDoneFunc(func(key tcell.Key) {
		if e.inputMode == inputSearch {
			switch key {
			case tcell.KeyTab:
				e.searchNext()
			case tcell.KeyBacktab:
				e.searchPrev()
			case tcell.KeyEnter:
				e.clearSearch()
				e.hideInput()
			case tcell.KeyEscape:
				e.cancelInput()
			}
			return
		}
		switch key {
		case tcell.KeyEnter:
			e.submitInput()
		case tcell.KeyEscape:
			e.cancelInput()
		}
	})
	e.inputField.SetChangedFunc(func(text string) {
		switch e.inputMode {
		case inputSearch:
			e.updateSearch(text)
		case inputFilter:
			e.updateFileFilter(text)
		}
	})

	e.applyTheme(e.themeIdx)
	e.helpLines = helpText
	e.pages = tview.NewPages()
}

// handleInputKey handles keys in the input line that need more than text
// editing: list navigation while filtering and single-key y/n answers.
func (e *Editor) handleInputKey(event *tcell.EventKey) *tcell.EventKey {
	switch e.inputMode {
	case inputFilter:
		switch event.Key() {
		case tcell.KeyUp, tcell.KeyDown, tcell.KeyPgUp, tcell.KeyPgDn, tcell.KeyHome, tcell.KeyEnd:
			e.handleSidebarKey(event)
			return nil
		case tcell.KeyEnter:
			e.clearSidebarFilter()
			e.hideInput()
			e.onSidebarSelectItem(e.sidebarIdx)
			return nil
		case tcell.KeyEscape:
			e.cancelInput()
			return nil
		}
	case inputConfirm:
		if event.Key() == tcell.KeyRune {
			switch event.Rune() {
			case 'y', 'Y':
				e.inputField.SetText("y")
				e.submitInput()
			case 'n', 'N':
				e.cancelInput()
			}
			return nil
		}
	}
	return event
}

var helpText = []string{
	"  KEYBOARD SHORTCUTS",
	"  ─────────────────────────",
	"",
	"  GLOBAL",
	"    F1                     Show this help",
	"    Ctrl+P                 Fuzzy file finder",
	"    Ctrl+K / Ctrl+Shift+F  Text search across files",
	"    Ctrl+S                 Save file",
	"    Ctrl+N                 New file (end with / for dir)",
	"    Ctrl+B                 Focus sidebar (again: hide)",
	"    Ctrl+R                 Toggle dotfiles",
	"    Ctrl+Q                 Quit",
	"    Alt+T                  Theme picker",
	"    Alt+D                  Diff view (revert hunks)",
	"    Alt+Left / Right       Switch tabs",
	"    Shift+Alt+Left/Right   Resize sidebar",
	"",
	"  EDITOR MODE",
	"    Ctrl+F                 Search",
	"    Ctrl+Z / Ctrl+Y        Undo / Redo",
	"    Ctrl+O                 Open file",
	"    Ctrl+C / V / X         Copy / Paste / Cut",
	"    Ctrl+A                 Select all",
	"    Ctrl+D                 Duplicate line",
	"    Ctrl+/                 Toggle comment",
	"    Ctrl+W                 Close tab",
	"    Ctrl+T                 Reveal file in sidebar",
	"    Ctrl+G                 Go to line",
	"    Arrows                 Move cursor",
	"    Shift+Arrows/Home/End  Extend selection",
	"    Ctrl+Left / Right      Word jump",
	"    Home / End             Line start / end",
	"    Ctrl+Home / Ctrl+End   Start / end of file",
	"    PgUp / PgDn            Scroll page",
	"    Delete / Shift+Del     Delete forward / line",
	"    Tab / Shift+Tab        Indent / Unindent",
	"    Escape                 Clear selection",
	"    Mouse                  Click, drag, wheel",
	"",
	"  SIDEBAR MODE",
	"    Up / Down              Navigate files",
	"    Enter / Right          Open file / directory",
	"    Left                   Parent directory",
	"    Ctrl+F                 Filter files",
	"    Delete                 Delete file",
	"    Escape                 Clear filter / focus editor",
	"    Tab                    Focus editor",
	"    Home / End / PgUp/Dn   Navigate list",
	"",
	"  SEARCH (Ctrl+F)",
	"    Tab / Shift+Tab        Next / previous match",
	"    Enter                  Keep cursor at match",
	"    Escape                 Cancel, return to start",
	"",
	"  FILTER (sidebar Ctrl+F)",
	"    Up / Down              Navigate matches",
	"    Enter                  Open selected entry",
	"    Escape                 Clear filter",
	"",
	"  ─────────────────────────",
	"  Up/Down scroll  ·  Escape close",
}

func (e *Editor) buildLayout() {
	content := tview.NewFlex().SetDirection(tview.FlexColumn)
	if e.showSidebar {
		content.AddItem(e.sidebar, e.sidebarWidth, 0, false)
	}
	content.AddItem(e.editorBox, 0, 1, true)

	e.mainFlex = tview.NewFlex().SetDirection(tview.FlexRow)
	e.mainFlex.AddItem(content, 0, 1, true)
	if e.inputMode != inputNone {
		e.mainFlex.AddItem(e.inputField, 1, 0, true)
	} else {
		e.mainFlex.AddItem(e.statusBox, 1, 0, false)
	}

	e.pages.AddPage("main", e.mainFlex, true, true)
}

// rebuildLayout recreates the layout (e.g. after the sidebar is shown, hidden
// or resized) and restores focus.
func (e *Editor) rebuildLayout() {
	e.pages.RemovePage("main")
	e.buildLayout()
	if e.inputMode != inputNone {
		e.app.SetFocus(e.inputField)
	} else {
		e.setMode(e.mode)
	}
}

func (e *Editor) Run() error {
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				e.app.QueueUpdate(e.refreshGit)
			}
		}
	}()
	err := e.app.Run()
	close(done)
	return err
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("nn: ")

	e := &Editor{}
	e.Init()
	if len(os.Args) > 1 {
		arg := os.Args[1]
		if fi, err := os.Stat(arg); err == nil && fi.IsDir() {
			abs, _ := filepath.Abs(arg)
			e.changeSidebarDir(abs)
		} else {
			e.loadFile(arg)
		}
	}
	if e.filename == "" {
		e.setMode(modeSidebar)
	} else {
		e.setMode(modeEditor)
	}
	if err := e.Run(); err != nil {
		log.Fatal(err)
	}
}

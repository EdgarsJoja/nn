package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

type Point struct{ X, Y int }

// before reports whether p comes before q in buffer order.
func (p Point) before(q Point) bool {
	return p.Y < q.Y || (p.Y == q.Y && p.X < q.X)
}

type Selection struct {
	Active bool
	Start  Point
	End    Point
}

// ordered returns the selection endpoints with the earlier one first.
func (s Selection) ordered() (Point, Point) {
	if s.End.before(s.Start) {
		return s.End, s.Start
	}
	return s.Start, s.End
}

// contains reports whether p lies inside the selection (end exclusive).
func (s Selection) contains(p Point) bool {
	if !s.Active {
		return false
	}
	start, end := s.ordered()
	return !p.before(start) && p.before(end)
}

type undoState struct {
	buffer    []string
	cursor    Point
	selection Selection
	seq       int
}

type FileTab struct {
	filename     string // path as given when opened (used for display and language detection)
	filepath     string // absolute path
	buffer       []string
	cursor       Point
	offset       Point
	selection    Selection
	modified     bool
	crlf         bool // file uses CRLF line endings; restored on save
	syntaxTokens []syntaxToken
	tokensDirty  bool // buffer changed since syntaxTokens were computed
	gitLineStat  []byte
	inHead       bool     // file exists in the HEAD commit
	headLines    []string // file content at HEAD, split into lines

	undoStack []undoState
	redoStack []undoState
	lastOp    int
	seq       int // identifies the current buffer version
	nextSeq   int
	savedSeq  int // version last read from or written to disk
}

func newTab() *FileTab {
	return &FileTab{buffer: []string{""}}
}

// path returns the tab's absolute path, falling back to its display name.
func (t *FileTab) path() string {
	if t.filepath != "" {
		return t.filepath
	}
	return t.filename
}

func (e *Editor) activeFile() *FileTab {
	return e.openFiles[e.activeTab]
}

const maxUndo = 100

const (
	opNone     = 0
	opInsert   = 1
	opDeleteBk = 2
	opDeleteFd = 3
)

func undoGroup(op int) int {
	if op == opDeleteBk || op == opDeleteFd {
		return opDeleteBk
	}
	return op
}

func (e *Editor) snapshot() undoState {
	return undoState{
		buffer:    append([]string(nil), e.buffer...),
		cursor:    e.cursor,
		selection: e.selection,
		seq:       e.activeFile().seq,
	}
}

// saveUndoState records the buffer before a modification. Consecutive edits
// of the same kind are merged into one undo step until breakUndoGroup is called.
func (e *Editor) saveUndoState(op int) {
	t := e.activeFile()
	if op != opNone && undoGroup(op) == undoGroup(t.lastOp) && len(t.undoStack) > 0 {
		return
	}
	t.undoStack = append(t.undoStack, e.snapshot())
	if len(t.undoStack) > maxUndo {
		t.undoStack = append([]undoState(nil), t.undoStack[1:]...)
	}
	t.redoStack = nil
	t.lastOp = op
	t.nextSeq++
	t.seq = t.nextSeq
}

// breakUndoGroup makes the next edit start a new undo step.
func (e *Editor) breakUndoGroup() {
	e.activeFile().lastOp = opNone
}

func (e *Editor) restoreUndoState(s undoState) {
	t := e.activeFile()
	e.buffer = s.buffer
	e.cursor = s.cursor
	e.selection = s.selection
	t.seq = s.seq
	t.lastOp = opNone
	e.cursorInBounds()
	e.scrollCursor()
	e.setModified()
}

func (e *Editor) undo() {
	t := e.activeFile()
	if len(t.undoStack) == 0 {
		e.msg("no undo history")
		return
	}
	t.redoStack = append(t.redoStack, e.snapshot())
	s := t.undoStack[len(t.undoStack)-1]
	t.undoStack = t.undoStack[:len(t.undoStack)-1]
	e.restoreUndoState(s)
	e.msg("undo")
}

func (e *Editor) redo() {
	t := e.activeFile()
	if len(t.redoStack) == 0 {
		e.msg("no redo history")
		return
	}
	t.undoStack = append(t.undoStack, e.snapshot())
	s := t.redoStack[len(t.redoStack)-1]
	t.redoStack = t.redoStack[:len(t.redoStack)-1]
	e.restoreUndoState(s)
	e.msg("redo")
}

// setModified must be called after every buffer change. It updates the
// modified flag and schedules re-tokenization and git line stats.
func (e *Editor) setModified() {
	t := e.activeFile()
	e.modified = t.seq != t.savedSeq
	t.modified = e.modified
	t.buffer = e.buffer
	t.tokensDirty = true
	e.scheduleReparse()
}

func (e *Editor) saveCurrentTab() {
	if e.activeTab < len(e.openFiles) {
		t := e.openFiles[e.activeTab]
		t.buffer = e.buffer
		t.cursor = e.cursor
		t.offset = e.offset
		t.selection = e.selection
		t.filename = e.filename
		t.modified = e.modified
	}
}

func (e *Editor) restoreTab(idx int) {
	if idx < 0 || idx >= len(e.openFiles) {
		return
	}
	t := e.openFiles[idx]
	e.buffer = t.buffer
	e.cursor = t.cursor
	e.offset = t.offset
	e.selection = t.selection
	e.filename = t.filename
	e.modified = t.modified
	e.activeTab = idx
	e.haveWantX = false
	e.adjustTabOffset()
	e.gitDirty = true
	if t.tokensDirty {
		e.scheduleReparse()
	}
}

func (e *Editor) tabLabel(i int) string {
	t := e.openFiles[i]
	label := filepath.Base(t.filename)
	if t.filename == "" {
		label = "untitled"
	}
	modified := t.modified
	if i == e.activeTab {
		modified = e.modified
	}
	if modified {
		label += " •"
	}
	return label
}

func (e *Editor) tabWidth(i int) int {
	return textWidth(" "+e.tabLabel(i)+" ") + 1
}

func (e *Editor) adjustTabOffset() {
	if len(e.openFiles) == 0 {
		e.tabOffset = 0
		return
	}
	if e.activeTab < e.tabOffset {
		e.tabOffset = e.activeTab
	}

	_, _, availW, _ := e.editorBox.GetRect()
	if availW < 40 {
		availW = 40
	}

	targetEnd := 0
	for i := e.tabOffset; i <= e.activeTab; i++ {
		targetEnd += e.tabWidth(i)
	}
	for targetEnd > availW && e.tabOffset < e.activeTab {
		targetEnd -= e.tabWidth(e.tabOffset)
		e.tabOffset++
	}
}

func (e *Editor) switchToTab(idx int) {
	if idx == e.activeTab || idx < 0 || idx >= len(e.openFiles) {
		return
	}
	e.saveCurrentTab()
	e.restoreTab(idx)
	e.refreshGitTab()
}

func (e *Editor) switchTab(dir int) {
	if len(e.openFiles) < 2 {
		return
	}
	next := (e.activeTab + dir + len(e.openFiles)) % len(e.openFiles)
	e.switchToTab(next)
	e.msg("tab: " + e.tabLabel(next))
}

func (e *Editor) closeTab() {
	if e.modified {
		e.confirm("discard changes to "+e.tabLabel(e.activeTab)+"?", e.forceCloseTab)
		return
	}
	e.forceCloseTab()
}

func (e *Editor) forceCloseTab() {
	if len(e.openFiles) <= 1 {
		e.openFiles[0] = newTab()
		e.restoreTab(0)
		e.msg("closed tab")
		if e.showSidebar {
			e.setMode(modeSidebar)
		}
		return
	}
	idx := e.activeTab
	e.openFiles = append(e.openFiles[:idx], e.openFiles[idx+1:]...)
	if idx >= len(e.openFiles) {
		idx = len(e.openFiles) - 1
	}
	e.restoreTab(idx)
	e.refreshGitTab()
	e.msg("closed tab")
}

// findTab returns the index of the tab holding absPath, or -1.
func (e *Editor) findTab(absPath string) int {
	for i, t := range e.openFiles {
		if t.filepath != "" && t.filepath == absPath {
			return i
		}
	}
	return -1
}

// isPristine reports whether the only open tab is an untouched untitled buffer.
func (e *Editor) isPristine() bool {
	return len(e.openFiles) == 1 && e.filename == "" && !e.modified &&
		len(e.buffer) == 1 && e.buffer[0] == ""
}

// openTab adds a tab (or replaces a pristine untitled one) and activates it.
func (e *Editor) openTab(t *FileTab) {
	if e.isPristine() {
		e.openFiles[0] = t
		e.restoreTab(0)
		return
	}
	e.saveCurrentTab()
	e.openFiles = append(e.openFiles, t)
	e.restoreTab(len(e.openFiles) - 1)
}

const (
	maxFileSize = 10 * 1024 * 1024
	maxLines    = 100000
	maxLineLen  = 10000
)

func isValidBuffer(buf []string) bool {
	if len(buf) > maxLines {
		return false
	}
	for _, line := range buf {
		if len(line) > maxLineLen && len([]rune(line)) > maxLineLen {
			return false
		}
	}
	return true
}

// readFileLines reads a text file and splits it into lines, stripping CRLF.
func readFileLines(path string) (lines []string, crlf bool, err error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, false, err
	}
	if fi.IsDir() {
		return nil, false, fmt.Errorf("%s is a directory", filepath.Base(path))
	}
	if fi.Size() > maxFileSize {
		return nil, false, fmt.Errorf("file too large (%dMB, max 10MB)", fi.Size()/(1024*1024))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	if isBinaryData(data) {
		return nil, false, fmt.Errorf("cannot open binary file")
	}
	content := string(data)
	if strings.Contains(content, "\r\n") {
		crlf = true
		content = strings.ReplaceAll(content, "\r\n", "\n")
	}
	lines = strings.Split(content, "\n")
	if !isValidBuffer(lines) {
		return nil, false, fmt.Errorf("file has too many lines or a line is too long")
	}
	return lines, crlf, nil
}

func (e *Editor) loadFile(path string) bool {
	absPath, err := filepath.Abs(path)
	if err != nil {
		e.msg("error: " + err.Error())
		return false
	}
	if i := e.findTab(absPath); i >= 0 {
		e.switchToTab(i)
		e.msg("switched to " + filepath.Base(path))
		return true
	}
	buf, crlf, err := readFileLines(path)
	if err != nil {
		e.msg("error: " + err.Error())
		return false
	}
	e.openTab(&FileTab{filename: path, filepath: absPath, buffer: buf, crlf: crlf})
	e.msg("opened " + filepath.Base(path))
	e.refreshGitTab()
	return true
}

func (e *Editor) saveFile(path string) bool {
	t := e.activeFile()
	absPath, err := filepath.Abs(path)
	if err != nil {
		e.msg("error: " + err.Error())
		return false
	}
	if i := e.findTab(absPath); i >= 0 && i != e.activeTab {
		e.msg("error: " + filepath.Base(path) + " is open in another tab")
		return false
	}
	sep := "\n"
	if t.crlf {
		sep = "\r\n"
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		e.msg("error: " + err.Error())
		return false
	}
	if err := os.WriteFile(absPath, []byte(strings.Join(e.buffer, sep)), 0o644); err != nil {
		e.msg("error: " + err.Error())
		return false
	}
	if absPath != t.filepath {
		// New name: language and git state may differ.
		t.syntaxTokens = nil
		t.inHead = false
		t.headLines = nil
		t.gitLineStat = nil
	}
	e.filename = path
	t.filepath = absPath
	t.savedSeq = t.seq
	t.lastOp = opNone
	e.modified = false
	e.saveCurrentTab()
	e.msg("saved " + filepath.Base(path))
	return true
}

// selectionBounds returns the ordered selection clamped to the buffer.
func (e *Editor) selectionBounds() (Point, Point) {
	start, end := e.selection.ordered()
	clampPt := func(p Point) Point {
		p.Y = clamp(p.Y, 0, len(e.buffer)-1)
		p.X = clamp(p.X, 0, e.lineLen(p.Y))
		return p
	}
	return clampPt(start), clampPt(end)
}

func (e *Editor) selectedText() string {
	if !e.selection.Active {
		return ""
	}
	start, end := e.selectionBounds()
	var lines []string
	for y := start.Y; y <= end.Y; y++ {
		runes := []rune(e.buffer[y])
		switch {
		case y == start.Y && y == end.Y:
			lines = append(lines, string(runes[start.X:end.X]))
		case y == start.Y:
			lines = append(lines, string(runes[start.X:]))
		case y == end.Y:
			lines = append(lines, string(runes[:end.X]))
		default:
			lines = append(lines, e.buffer[y])
		}
	}
	return strings.Join(lines, "\n")
}

// selectedLineRange returns the lines covered by the selection, or the
// cursor line. A selection ending at column 0 does not include that line.
func (e *Editor) selectedLineRange() (int, int) {
	if !e.selection.Active {
		return e.cursor.Y, e.cursor.Y
	}
	start, end := e.selectionBounds()
	endY := end.Y
	if end.X == 0 && endY > start.Y {
		endY--
	}
	return start.Y, endY
}

// reselectLines selects whole lines startY..endY.
func (e *Editor) reselectLines(startY, endY int) {
	e.selection = Selection{
		Active: true,
		Start:  Point{X: 0, Y: startY},
		End:    Point{X: e.lineLen(endY), Y: endY},
	}
}

func (e *Editor) deleteSelection() {
	if !e.selection.Active {
		return
	}
	start, end := e.selectionBounds()
	first := []rune(e.buffer[start.Y])
	last := []rune(e.buffer[end.Y])
	e.buffer[start.Y] = string(first[:start.X]) + string(last[end.X:])
	if end.Y > start.Y {
		e.buffer = append(e.buffer[:start.Y+1], e.buffer[end.Y+1:]...)
	}
	e.cursor = start
	e.selection = Selection{}
	e.setModified()
}

func isBlank(s string) bool {
	return s != "" && strings.Trim(s, " \t") == ""
}

func (e *Editor) prevRuneIsSpace() bool {
	if e.cursor.X == 0 {
		return true
	}
	runes := []rune(e.buffer[e.cursor.Y])
	if e.cursor.X > len(runes) {
		return false
	}
	r := runes[e.cursor.X-1]
	return r == ' ' || r == '\t'
}

// insertText inserts typed text at the cursor, replacing any selection.
// Newlines auto-indent. Typing is grouped into word-sized undo steps.
func (e *Editor) insertText(text string) {
	if e.selection.Active || text == "\n" || (isBlank(text) && !e.prevRuneIsSpace()) {
		e.breakUndoGroup()
	}
	e.saveUndoState(opInsert)
	e.deleteSelection()
	for _, ch := range text {
		runes := []rune(e.buffer[e.cursor.Y])
		if ch == '\n' {
			rest := string(runes[e.cursor.X:])
			e.buffer[e.cursor.Y] = string(runes[:e.cursor.X])
			indent := ""
			if e.cursor.X > 0 {
				indent = leadingWhitespace(runes)
				rest = indent + strings.TrimLeft(rest, " \t")
			}
			e.buffer = append(e.buffer, "")
			copy(e.buffer[e.cursor.Y+2:], e.buffer[e.cursor.Y+1:])
			e.buffer[e.cursor.Y+1] = rest
			e.cursor.Y++
			e.cursor.X = len([]rune(indent))
			continue
		}
		newLine := make([]rune, 0, len(runes)+1)
		newLine = append(newLine, runes[:e.cursor.X]...)
		newLine = append(newLine, ch)
		newLine = append(newLine, runes[e.cursor.X:]...)
		e.buffer[e.cursor.Y] = string(newLine)
		e.cursor.X++
	}
	e.setModified()
}

// pasteText inserts text verbatim (no auto-indent) as a single undo step.
func (e *Editor) pasteText(text string) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	if text == "" {
		return
	}
	e.saveUndoState(opNone)
	e.deleteSelection()
	lines := strings.Split(text, "\n")
	runes := []rune(e.buffer[e.cursor.Y])
	head := string(runes[:e.cursor.X])
	tail := string(runes[e.cursor.X:])
	lastLen := len([]rune(lines[len(lines)-1]))
	if len(lines) == 1 {
		e.buffer[e.cursor.Y] = head + lines[0] + tail
		e.cursor.X += lastLen
	} else {
		replacement := make([]string, len(lines))
		copy(replacement, lines)
		replacement[0] = head + lines[0]
		replacement[len(lines)-1] = lines[len(lines)-1] + tail
		newBuf := make([]string, 0, len(e.buffer)+len(lines)-1)
		newBuf = append(newBuf, e.buffer[:e.cursor.Y]...)
		newBuf = append(newBuf, replacement...)
		newBuf = append(newBuf, e.buffer[e.cursor.Y+1:]...)
		e.buffer = newBuf
		e.cursor.Y += len(lines) - 1
		e.cursor.X = lastLen
	}
	e.breakUndoGroup()
	e.setModified()
}

var (
	clipOnce          sync.Once
	clipCopy, clipGet []string
)

// clipboardCommands picks the system clipboard tools available on this machine.
func clipboardCommands() ([]string, []string) {
	clipOnce.Do(func() {
		has := func(name string) bool {
			_, err := exec.LookPath(name)
			return err == nil
		}
		switch {
		case runtime.GOOS == "darwin":
			clipCopy, clipGet = []string{"pbcopy"}, []string{"pbpaste"}
		case os.Getenv("WAYLAND_DISPLAY") != "" && has("wl-copy") && has("wl-paste"):
			clipCopy, clipGet = []string{"wl-copy"}, []string{"wl-paste", "--no-newline"}
		case has("xclip"):
			clipCopy = []string{"xclip", "-i", "-selection", "clipboard"}
			clipGet = []string{"xclip", "-o", "-selection", "clipboard"}
		case has("xsel"):
			clipCopy = []string{"xsel", "--clipboard", "--input"}
			clipGet = []string{"xsel", "--clipboard", "--output"}
		}
	})
	return clipCopy, clipGet
}

func writeClipboard(text string) {
	args, _ := clipboardCommands()
	if args == nil {
		return
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin = strings.NewReader(text)
	cmd.Run()
}

func readClipboard() string {
	_, args := clipboardCommands()
	if args == nil {
		return ""
	}
	out, err := exec.Command(args[0], args[1:]...).Output()
	if err != nil {
		return ""
	}
	return string(out)
}

func (e *Editor) copySel() {
	if t := e.selectedText(); t != "" {
		e.clipboard = t
		writeClipboard(t)
		e.msg("copied")
	}
}

func (e *Editor) cutSel() {
	t := e.selectedText()
	if t == "" {
		return
	}
	e.saveUndoState(opNone)
	e.clipboard = t
	writeClipboard(t)
	e.deleteSelection()
	e.msg("cut")
}

func (e *Editor) pasteClip() {
	text := readClipboard()
	if text == "" {
		text = e.clipboard
	}
	if text == "" {
		e.msg("clipboard is empty")
		return
	}
	e.pasteText(text)
	e.msg("pasted")
}

// commentPrefix returns the line comment prefix for a language, or "" if the
// language has no line comments.
func commentPrefix(lang string) string {
	switch lang {
	case "python", "ruby", "bash", "r", "yaml", "toml", "makefile",
		"nix", "fish", "terraform", "dockerfile", "gitignore", "ini",
		"elixir":
		return "# "
	case "sql", "lua":
		return "-- "
	case "markdown", "html", "xml", "css", "json":
		return ""
	}
	return "// "
}

// unindentLine removes one tab or up to four leading spaces and returns the
// number of characters removed.
func unindentLine(line *string) int {
	if strings.HasPrefix(*line, "\t") {
		*line = (*line)[1:]
		return 1
	}
	spaces := 0
	for spaces < 4 && spaces < len(*line) && (*line)[spaces] == ' ' {
		spaces++
	}
	*line = (*line)[spaces:]
	return spaces
}

func (e *Editor) indentSelection() {
	startY, endY := e.selectedLineRange()
	e.saveUndoState(opNone)
	for y := startY; y <= endY; y++ {
		e.buffer[y] = "\t" + e.buffer[y]
	}
	if e.cursor.Y >= startY && e.cursor.Y <= endY {
		e.cursor.X++
	}
	e.reselectLines(startY, endY)
	e.setModified()
}

func (e *Editor) unindentSelection() {
	startY, endY := e.selectedLineRange()
	canUnindent := false
	for y := startY; y <= endY; y++ {
		if strings.HasPrefix(e.buffer[y], "\t") || strings.HasPrefix(e.buffer[y], " ") {
			canUnindent = true
			break
		}
	}
	if !canUnindent {
		return
	}
	e.saveUndoState(opNone)
	for y := startY; y <= endY; y++ {
		n := unindentLine(&e.buffer[y])
		if y == e.cursor.Y {
			e.cursor.X = max(0, e.cursor.X-n)
		}
	}
	if e.selection.Active {
		e.reselectLines(startY, endY)
	}
	e.setModified()
}

func (e *Editor) toggleComment() {
	prefix := commentPrefix(langFromExt(e.filename))
	if prefix == "" {
		e.msg("no line comments for this file type")
		return
	}
	bare := strings.TrimRight(prefix, " ")
	startY, endY := e.selectedLineRange()

	allCommented, anyCode := true, false
	for y := startY; y <= endY; y++ {
		trimmed := strings.TrimLeft(e.buffer[y], " \t")
		if trimmed == "" {
			continue
		}
		anyCode = true
		if !strings.HasPrefix(trimmed, bare) {
			allCommented = false
			break
		}
	}
	if !anyCode {
		return
	}

	e.saveUndoState(opNone)
	for y := startY; y <= endY; y++ {
		line := e.buffer[y]
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed == "" {
			continue
		}
		ws := line[:len(line)-len(trimmed)]
		var newLine string
		if allCommented {
			rest := trimmed[len(bare):]
			if bare != prefix && strings.HasPrefix(rest, " ") {
				rest = rest[1:]
			}
			newLine = ws + rest
		} else {
			newLine = ws + prefix + trimmed
		}
		if y == e.cursor.Y {
			wsLen := len([]rune(ws))
			if e.cursor.X > wsLen {
				delta := len([]rune(newLine)) - len([]rune(line))
				e.cursor.X = max(wsLen, e.cursor.X+delta)
			}
		}
		e.buffer[y] = newLine
	}
	if e.selection.Active {
		e.reselectLines(startY, endY)
	}
	e.setModified()
	e.msg("comment toggled")
}

func leadingWhitespace(runes []rune) string {
	n := 0
	for n < len(runes) && (runes[n] == ' ' || runes[n] == '\t') {
		n++
	}
	return string(runes[:n])
}

// isBinaryData reports whether data looks binary (contains a NUL byte in the
// first 8000 bytes).
func isBinaryData(data []byte) bool {
	if len(data) > 8000 {
		data = data[:8000]
	}
	return bytes.IndexByte(data, 0) >= 0
}

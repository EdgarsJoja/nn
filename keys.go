package main

import (
	"path/filepath"
	"unicode"

	"github.com/gdamore/tcell/v2"
)

// handleGlobalKey runs before any widget sees a key. It routes keys to open
// overlays and handles shortcuts that work in both editor and sidebar mode.
func (e *Editor) handleGlobalKey(event *tcell.EventKey) *tcell.EventKey {
	switch {
	case e.showFuzzy:
		e.handleFuzzyKey(event)
		return nil
	case e.showTextSearch:
		e.handleTextSearchKey(event)
		return nil
	case e.showThemePicker:
		e.handleThemePickerKey(event)
		return nil
	case e.showDiff:
		e.handleDiffKey(event)
		return nil
	case e.showHelp:
		e.handleHelpKey(event)
		return nil
	}

	key, mod := event.Key(), event.Modifiers()
	// Always consume Ctrl+C: tview would otherwise quit the application.
	if key == tcell.KeyCtrlC {
		if e.mode == modeEditor && e.inputMode == inputNone {
			e.copySel()
		}
		return nil
	}
	if e.inputMode != inputNone {
		return event
	}

	alt := mod&tcell.ModAlt != 0
	shift := mod&tcell.ModShift != 0
	if key == tcell.KeyRune && alt {
		switch unicode.ToLower(event.Rune()) {
		case 't':
			e.cmdThemePicker()
			return nil
		case 'd':
			e.cmdDiff()
			return nil
		}
	}
	if alt && (key == tcell.KeyLeft || key == tcell.KeyRight) {
		dir := 1
		if key == tcell.KeyLeft {
			dir = -1
		}
		if shift {
			e.resizeSidebar(dir)
		} else {
			e.switchTab(dir)
		}
		return nil
	}

	switch key {
	case tcell.KeyF1:
		e.cmdHelp()
	case tcell.KeyCtrlK:
		e.cmdTextSearch()
	case tcell.KeyCtrlF:
		if !shift {
			return event // mode-specific: search or filter
		}
		e.cmdTextSearch()
	case tcell.KeyCtrlP:
		e.cmdFuzzyFinder()
	case tcell.KeyCtrlQ:
		e.cmdQuit()
	case tcell.KeyCtrlS:
		e.cmdSave()
	case tcell.KeyCtrlN:
		e.cmdNew()
	case tcell.KeyCtrlR:
		e.toggleDotfiles()
	case tcell.KeyCtrlB:
		e.toggleSidebar()
	default:
		return event
	}
	return nil
}

func (e *Editor) handleFuzzyKey(event *tcell.EventKey) {
	switch event.Key() {
	case tcell.KeyRune:
		if event.Modifiers()&(tcell.ModAlt|tcell.ModCtrl) != 0 {
			return
		}
		e.fuzzyQuery += string(event.Rune())
		e.updateFuzzy(e.fuzzyQuery)
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		e.fuzzyQuery = trimLastRune(e.fuzzyQuery)
		e.updateFuzzy(e.fuzzyQuery)
	case tcell.KeyEnter:
		e.fuzzyOpen()
	case tcell.KeyEscape:
		e.fuzzyCancel()
	case tcell.KeyUp:
		e.fuzzyMove(-1)
	case tcell.KeyDown:
		e.fuzzyMove(1)
	case tcell.KeyPgUp:
		e.fuzzyMove(-fuzzyRows)
	case tcell.KeyPgDn:
		e.fuzzyMove(fuzzyRows)
	case tcell.KeyHome:
		e.fuzzyMove(-len(e.fuzzyResults))
	case tcell.KeyEnd:
		e.fuzzyMove(len(e.fuzzyResults))
	}
}

func (e *Editor) handleTextSearchKey(event *tcell.EventKey) {
	rows := e.textSearchRowCount()
	switch event.Key() {
	case tcell.KeyRune:
		if event.Modifiers()&(tcell.ModAlt|tcell.ModCtrl) != 0 {
			return
		}
		e.textSearchQuery += string(event.Rune())
		e.debounceTextSearch()
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		e.textSearchQuery = trimLastRune(e.textSearchQuery)
		e.debounceTextSearch()
	case tcell.KeyEnter:
		e.textSearchOpen()
	case tcell.KeyEscape:
		e.textSearchCancel()
	case tcell.KeyUp:
		e.textSearchMove(-1)
	case tcell.KeyDown:
		e.textSearchMove(1)
	case tcell.KeyPgUp:
		e.textSearchMove(-rows)
	case tcell.KeyPgDn:
		e.textSearchMove(rows)
	case tcell.KeyHome:
		e.textSearchMove(-len(e.textSearchResults))
	case tcell.KeyEnd:
		e.textSearchMove(len(e.textSearchResults))
	case tcell.KeyLeft:
		e.textSearchScroll(-8)
	case tcell.KeyRight:
		e.textSearchScroll(8)
	}
}

func (e *Editor) handleThemePickerKey(event *tcell.EventKey) {
	switch event.Key() {
	case tcell.KeyUp:
		e.themePickerMove(-1)
	case tcell.KeyDown:
		e.themePickerMove(1)
	case tcell.KeyPgUp:
		e.themePickerMove(-e.themePickerRowCount())
	case tcell.KeyPgDn:
		e.themePickerMove(e.themePickerRowCount())
	case tcell.KeyHome:
		e.themePickerMove(-len(themes))
	case tcell.KeyEnd:
		e.themePickerMove(len(themes))
	case tcell.KeyEnter:
		e.themePickerConfirm()
	case tcell.KeyEscape:
		e.themePickerCancel()
	}
}

func (e *Editor) handleDiffKey(event *tcell.EventKey) {
	switch event.Key() {
	case tcell.KeyEscape:
		e.showDiff = false
		e.msg("")
	case tcell.KeyUp:
		e.diffUp()
	case tcell.KeyDown:
		e.diffDown()
	case tcell.KeyPgUp:
		e.diffPgUp()
	case tcell.KeyPgDn:
		e.diffPgDn()
	case tcell.KeyHome:
		e.diffHome()
	case tcell.KeyEnd:
		e.diffEnd()
	case tcell.KeyEnter:
		e.diffRevertHunk()
	}
}

func (e *Editor) handleHelpKey(event *tcell.EventKey) {
	switch event.Key() {
	case tcell.KeyEscape, tcell.KeyF1:
		e.showHelp = false
	case tcell.KeyUp:
		e.helpOffset--
	case tcell.KeyDown:
		e.helpOffset++
	case tcell.KeyPgUp:
		e.helpOffset -= 10
	case tcell.KeyPgDn:
		e.helpOffset += 10
	case tcell.KeyHome:
		e.helpOffset = 0
	case tcell.KeyEnd:
		e.helpOffset = len(e.helpLines)
	}
	e.helpOffset = max(0, e.helpOffset) // upper bound is applied when drawing
}

func (e *Editor) handleEditorKey(event *tcell.EventKey) *tcell.EventKey {
	key := event.Key()
	mod := event.Modifiers()
	hasShift := mod&tcell.ModShift != 0
	hasCtrl := mod&tcell.ModCtrl != 0
	hasAlt := mod&tcell.ModAlt != 0

	// Anything other than typing or deleting ends the current undo group.
	switch key {
	case tcell.KeyRune, tcell.KeyBackspace, tcell.KeyBackspace2, tcell.KeyDelete:
	default:
		e.breakUndoGroup()
	}
	// Vertical movement keeps the preferred column; everything else resets it.
	switch key {
	case tcell.KeyUp, tcell.KeyDown, tcell.KeyPgUp, tcell.KeyPgDn:
	default:
		e.haveWantX = false
	}

	if key == tcell.KeyCtrlUnderscore || (key == tcell.KeyRune && hasCtrl && event.Rune() == '/') {
		e.toggleComment()
		e.scrollCursor()
		return nil
	}

	switch key {
	case tcell.KeyCtrlV:
		e.pasteClip()
	case tcell.KeyCtrlX:
		e.cutSel()
	case tcell.KeyCtrlO:
		e.cmdOpen()
		return nil
	case tcell.KeyCtrlA:
		lastY := len(e.buffer) - 1
		e.selection = Selection{Start: Point{}, End: Point{X: e.lineLen(lastY), Y: lastY}, Active: true}
		e.msg("selected all")
		return nil
	case tcell.KeyCtrlD:
		e.duplicateLine()
	case tcell.KeyCtrlW:
		e.closeTab()
		return nil
	case tcell.KeyCtrlF:
		e.cmdSearch()
		return nil
	case tcell.KeyCtrlZ:
		e.undo()
	case tcell.KeyCtrlY:
		e.redo()
	case tcell.KeyCtrlT:
		e.cmdRevealInSidebar()
		return nil
	case tcell.KeyCtrlG:
		e.showInput(inputGoto, "go to line: ")
		return nil
	case tcell.KeyEscape:
		e.selection = Selection{}
		return nil
	case tcell.KeyUp:
		e.moveVertical(-1, hasShift)
	case tcell.KeyDown:
		e.moveVertical(1, hasShift)
	case tcell.KeyPgUp:
		e.moveVertical(-e.pageSize(), hasShift)
	case tcell.KeyPgDn:
		e.moveVertical(e.pageSize(), hasShift)
	case tcell.KeyLeft:
		e.beginMove(hasShift)
		if hasCtrl {
			e.moveWordLeft()
		} else if e.cursor.X > 0 {
			e.cursor.X--
		} else if e.cursor.Y > 0 {
			e.cursor.Y--
			e.cursor.X = e.lineLen(e.cursor.Y)
		}
		e.endMove(hasShift)
	case tcell.KeyRight:
		e.beginMove(hasShift)
		if hasCtrl {
			e.moveWordRight()
		} else if e.cursor.X < e.lineLen(e.cursor.Y) {
			e.cursor.X++
		} else if e.cursor.Y < len(e.buffer)-1 {
			e.cursor.Y++
			e.cursor.X = 0
		}
		e.endMove(hasShift)
	case tcell.KeyHome:
		e.beginMove(hasShift)
		if hasCtrl {
			e.cursor.Y = 0
		}
		e.cursor.X = 0
		e.endMove(hasShift)
	case tcell.KeyEnd:
		e.beginMove(hasShift)
		if hasCtrl {
			e.cursor.Y = len(e.buffer) - 1
		}
		e.cursor.X = e.lineLen(e.cursor.Y)
		e.endMove(hasShift)
	case tcell.KeyEnter:
		e.insertText("\n")
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		e.deleteBackward()
	case tcell.KeyDelete:
		if hasShift {
			e.deleteLine()
		} else {
			e.deleteForward()
		}
	case tcell.KeyTab:
		if e.selection.Active {
			e.indentSelection()
		} else {
			e.insertText("\t")
		}
	case tcell.KeyBacktab:
		e.unindentSelection()
	case tcell.KeyRune:
		if hasAlt {
			return event
		}
		e.insertText(string(event.Rune()))
	default:
		return event
	}

	e.cursorInBounds()
	e.scrollCursor()
	return nil
}

func (e *Editor) handleSidebarKey(event *tcell.EventKey) *tcell.EventKey {
	n := len(e.sidebarFiles)
	switch event.Key() {
	case tcell.KeyUp:
		e.sidebarIdx = max(0, e.sidebarIdx-1)
	case tcell.KeyDown:
		e.sidebarIdx = clamp(e.sidebarIdx+1, 0, max(0, n-1))
	case tcell.KeyHome:
		e.sidebarIdx = 0
	case tcell.KeyEnd:
		e.sidebarIdx = max(0, n-1)
	case tcell.KeyPgUp:
		e.sidebarIdx = max(0, e.sidebarIdx-e.getSidebarHeight())
	case tcell.KeyPgDn:
		e.sidebarIdx = clamp(e.sidebarIdx+e.getSidebarHeight(), 0, max(0, n-1))
	case tcell.KeyLeft:
		if parent := filepath.Dir(e.sidebarDir); parent != e.sidebarDir {
			e.changeSidebarDir(parent)
		}
	case tcell.KeyRight, tcell.KeyEnter:
		e.onSidebarSelectItem(e.sidebarIdx)
	case tcell.KeyCtrlF:
		e.showInput(inputFilter, "filter: ")
	case tcell.KeyDelete:
		e.deleteSidebarFile()
	case tcell.KeyEscape:
		if e.sidebarFilter != "" {
			e.clearSidebarFilter()
		} else {
			e.setMode(modeEditor)
		}
	case tcell.KeyTab:
		e.setMode(modeEditor)
	default:
		return event
	}
	e.ensureSidebarVisible()
	return nil
}

// beginMove prepares the selection for a cursor movement: with shift it
// starts (or keeps) a selection anchored at the cursor, without it clears it.
func (e *Editor) beginMove(shift bool) {
	if !shift {
		e.selection = Selection{}
		return
	}
	if !e.selection.Active {
		e.selection = Selection{Active: true, Start: e.cursor, End: e.cursor}
	}
}

// endMove finishes a cursor movement started with beginMove.
func (e *Editor) endMove(shift bool) {
	e.cursorInBounds()
	if shift {
		e.selection.End = e.cursor
		if e.selection.End == e.selection.Start {
			e.selection = Selection{}
		}
	}
}

// moveVertical moves the cursor by delta lines, keeping the preferred column.
func (e *Editor) moveVertical(delta int, shift bool) {
	e.beginMove(shift)
	if !e.haveWantX {
		e.wantX = bufToDisp([]rune(e.buffer[e.cursor.Y]), e.cursor.X)
		e.haveWantX = true
	}
	e.cursor.Y = clamp(e.cursor.Y+delta, 0, len(e.buffer)-1)
	e.cursor.X = dispToBuf([]rune(e.buffer[e.cursor.Y]), e.wantX)
	e.endMove(shift)
}

func (e *Editor) pageSize() int {
	_, th := e.textArea()
	return max(1, th-1)
}

func (e *Editor) deleteBackward() {
	if e.selection.Active {
		e.breakUndoGroup()
		e.saveUndoState(opDeleteBk)
		e.deleteSelection()
		return
	}
	if e.cursor.X == 0 && e.cursor.Y == 0 {
		return
	}
	e.saveUndoState(opDeleteBk)
	if e.cursor.X > 0 {
		runes := []rune(e.buffer[e.cursor.Y])
		e.buffer[e.cursor.Y] = string(runes[:e.cursor.X-1]) + string(runes[e.cursor.X:])
		e.cursor.X--
	} else {
		prev := e.lineLen(e.cursor.Y - 1)
		e.buffer[e.cursor.Y-1] += e.buffer[e.cursor.Y]
		e.buffer = append(e.buffer[:e.cursor.Y], e.buffer[e.cursor.Y+1:]...)
		e.cursor.Y--
		e.cursor.X = prev
	}
	e.setModified()
}

func (e *Editor) deleteForward() {
	if e.selection.Active {
		e.breakUndoGroup()
		e.saveUndoState(opDeleteFd)
		e.deleteSelection()
		return
	}
	runes := []rune(e.buffer[e.cursor.Y])
	if e.cursor.X >= len(runes) && e.cursor.Y >= len(e.buffer)-1 {
		return
	}
	e.saveUndoState(opDeleteFd)
	if e.cursor.X < len(runes) {
		e.buffer[e.cursor.Y] = string(runes[:e.cursor.X]) + string(runes[e.cursor.X+1:])
	} else {
		e.buffer[e.cursor.Y] += e.buffer[e.cursor.Y+1]
		e.buffer = append(e.buffer[:e.cursor.Y+1], e.buffer[e.cursor.Y+2:]...)
	}
	e.setModified()
}

func (e *Editor) deleteLine() {
	e.saveUndoState(opNone)
	e.selection = Selection{}
	if len(e.buffer) == 1 {
		e.buffer[0] = ""
	} else {
		y := e.cursor.Y
		e.buffer = append(e.buffer[:y], e.buffer[y+1:]...)
	}
	e.cursor.X = 0
	e.cursorInBounds()
	e.setModified()
	e.msg("deleted line")
}

func (e *Editor) duplicateLine() {
	e.saveUndoState(opNone)
	y := e.cursor.Y
	e.buffer = append(e.buffer[:y+1], append([]string{e.buffer[y]}, e.buffer[y+1:]...)...)
	e.cursor.Y++
	e.selection = Selection{}
	e.setModified()
	e.msg("duplicated line")
}

func isSpace(r rune) bool { return r == ' ' || r == '\t' }

func (e *Editor) moveWordLeft() {
	if e.cursor.X <= 0 {
		if e.cursor.Y > 0 {
			e.cursor.Y--
			e.cursor.X = e.lineLen(e.cursor.Y)
		}
		return
	}
	runes := []rune(e.buffer[e.cursor.Y])
	x := min(e.cursor.X, len(runes))
	for x > 0 && isSpace(runes[x-1]) {
		x--
	}
	for x > 0 && !isSpace(runes[x-1]) {
		x--
	}
	e.cursor.X = x
}

func (e *Editor) moveWordRight() {
	runes := []rune(e.buffer[e.cursor.Y])
	if e.cursor.X >= len(runes) {
		if e.cursor.Y < len(e.buffer)-1 {
			e.cursor.Y++
			e.cursor.X = 0
		}
		return
	}
	x := e.cursor.X
	for x < len(runes) && !isSpace(runes[x]) {
		x++
	}
	for x < len(runes) && isSpace(runes[x]) {
		x++
	}
	e.cursor.X = x
}

func trimLastRune(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return string(r[:len(r)-1])
}

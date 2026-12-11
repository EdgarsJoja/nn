package main

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/uniseg"
)

const (
	tabSize      = 4
	textCardRows = 5 // rows per text search result card
)

// ---------------------------------------------------------------------------
// Drawing helpers

// runeWidth returns the number of screen cells r occupies (tabs excluded).
func runeWidth(r rune) int {
	if r < 0x1100 {
		return 1
	}
	if w := uniseg.StringWidth(string(r)); w > 1 {
		return w
	}
	return 1
}

func textWidth(s string) int {
	w := 0
	for _, r := range s {
		w += runeWidth(r)
	}
	return w
}

// displayRune maps control characters to a visible placeholder.
func displayRune(r rune) rune {
	if r < ' ' || r == 0x7f {
		return '·'
	}
	return r
}

// drawText draws s at (x, y), clipped before column maxX, and returns the
// column after the last drawn rune.
func drawText(screen tcell.Screen, x, y, maxX int, s string, style tcell.Style) int {
	for _, r := range s {
		w := runeWidth(r)
		if x+w > maxX {
			break
		}
		screen.SetContent(x, y, displayRune(r), nil, style)
		x += w
	}
	return x
}

func fillRow(screen tcell.Screen, x, y, maxX int, style tcell.Style) {
	for ; x < maxX; x++ {
		screen.SetContent(x, y, ' ', nil, style)
	}
}

// drawBox draws a rounded box with a filled interior, clipped to the screen.
func drawBox(screen tcell.Screen, x, y, w, h int, bg tcell.Color) {
	sw, sh := screen.Size()
	border := tcell.StyleDefault.Background(bg).Foreground(colOverlay0)
	inner := tcell.StyleDefault.Background(bg).Foreground(colText)
	for dy := 0; dy < h; dy++ {
		for dx := 0; dx < w; dx++ {
			sx, sy := x+dx, y+dy
			if sx < 0 || sx >= sw || sy < 0 || sy >= sh {
				continue
			}
			ch, st := ' ', border
			switch {
			case dy == 0 && dx == 0:
				ch = '╭'
			case dy == 0 && dx == w-1:
				ch = '╮'
			case dy == h-1 && dx == 0:
				ch = '╰'
			case dy == h-1 && dx == w-1:
				ch = '╯'
			case dy == 0 || dy == h-1:
				ch = '─'
			case dx == 0 || dx == w-1:
				ch = '│'
			default:
				st = inner
			}
			screen.SetContent(sx, sy, ch, nil, st)
		}
	}
}

// drawScrollThumb draws a scrollbar thumb on column x for a list showing
// visible of total items starting at off, within rows starting at y.
func drawScrollThumb(screen tcell.Screen, x, y, rows, off, visible, total int, bg tcell.Color) {
	if total <= visible || rows <= 0 {
		return
	}
	pos := min(off*rows/max(1, total-visible), rows-1)
	screen.SetContent(x, y+pos, '▓', nil, tcell.StyleDefault.Background(bg).Foreground(colOverlay0))
}

// bufToDisp converts a rune index in line to a display column.
func bufToDisp(line []rune, bufX int) int {
	col := 0
	for i := 0; i < bufX && i < len(line); i++ {
		if line[i] == '\t' {
			col += tabSize - col%tabSize
		} else {
			col += runeWidth(line[i])
		}
	}
	return col
}

// dispToBuf converts a display column to the index of the rune covering it.
func dispToBuf(line []rune, dispX int) int {
	col := 0
	for i, r := range line {
		next := col + 1
		if r == '\t' {
			next = col + tabSize - col%tabSize
		} else {
			next = col + runeWidth(r)
		}
		if next > dispX {
			return i
		}
		col = next
	}
	return len(line)
}

// ---------------------------------------------------------------------------
// Sidebar

func (e *Editor) drawSidebar(screen tcell.Screen, x, y, width, height int) (int, int, int, int) {
	base := tcell.StyleDefault.Background(colMantle)
	for dy := 0; dy < height; dy++ {
		fillRow(screen, x, y+dy, x+width, base)
	}
	header := " Files "
	if e.sidebarFilter != "" {
		header = " Files (filtered) "
	}
	drawText(screen, x, y, x+width, header, tcell.StyleDefault.Background(colSurface0).Foreground(colBlue))

	activeRel, activeDirty := e.activeGitState()
	for i := 0; i < height-1 && i+e.sidebarOff < len(e.sidebarFiles); i++ {
		idx := i + e.sidebarOff
		name := e.sidebarFiles[idx]
		rowY := y + i + 1
		selected := e.mode == modeSidebar && idx == e.sidebarIdx

		fg, bg := colSubtext0, colMantle
		if selected {
			fg, bg = colText, colSurface1
		}
		if c, ok := e.sidebarGitColor(name, activeRel, activeDirty); ok {
			fg = c
		} else if strings.HasSuffix(name, "/") {
			fg = colBlue
		}
		st := tcell.StyleDefault.Background(bg).Foreground(fg)
		end := drawText(screen, x, rowY, x+width, " "+name, st)
		fillRow(screen, end, rowY, x+width, st)
	}
	return x, y, width, height
}

// ---------------------------------------------------------------------------
// Editor

func (e *Editor) drawEditor(screen tcell.Screen, x, y, width, height int) (int, int, int, int) {
	tab := e.activeFile()
	if e.gitDirty {
		e.gitDirty = false
		e.updateGitLineStat()
	}
	if tab.syntaxTokens == nil {
		e.tokenizeBuffer()
	}

	e.drawTabBar(screen, x, y, width)

	editX := x
	if e.showSidebar {
		editX = x + 1
	}
	textX, contentY := e.textOrigin()
	textW, contentH := e.textArea()
	maxX := textX + textW
	lnW := e.maxLineNumW()
	base := tcell.StyleDefault.Background(colBase)
	gutterSt := base.Foreground(colOverlay0)

	// Search matches on visible lines.
	type matchRange struct {
		start, end int
		active     bool
	}
	searchLen := len([]rune(e.searchQuery))
	searchByLine := map[int][]matchRange{}
	for mi, m := range e.searchMatches {
		if m.Y >= e.offset.Y && m.Y < e.offset.Y+contentH {
			searchByLine[m.Y] = append(searchByLine[m.Y], matchRange{m.X, m.X + searchLen, mi == e.searchIdx})
		}
	}

	for dy := 0; dy < contentH; dy++ {
		by := dy + e.offset.Y
		sy := contentY + dy
		if by >= len(e.buffer) {
			break
		}

		// Gutter: git marker + line number.
		fillRow(screen, editX, sy, textX, gutterSt)
		if by < len(tab.gitLineStat) {
			switch tab.gitLineStat[by] {
			case '~':
				screen.SetContent(editX, sy, '▎', nil, base.Foreground(colNumber))
			case '+':
				screen.SetContent(editX, sy, '▎', nil, base.Foreground(colGreen))
			}
		}
		drawText(screen, editX+1, sy, textX, fmt.Sprintf("%*d", lnW, by+1), gutterSt)

		// Text.
		line := []rune(e.buffer[by])
		offCol := bufToDisp(line, e.offset.X)
		col := offCol
		matches := searchByLine[by]
		for bx := e.offset.X; bx < len(line); bx++ {
			ch := line[bx]
			w := runeWidth(ch)
			if ch == '\t' {
				w = tabSize - col%tabSize
			}
			sx := textX + col - offCol
			if sx+w > maxX {
				break
			}
			fg := e.tokenColorAt(tab, by, bx)
			st := base.Foreground(fg)
			if e.selection.contains(Point{X: bx, Y: by}) {
				st = st.Background(colSurface1)
			}
			for _, m := range matches {
				if bx >= m.start && bx < m.end {
					if m.active {
						st = st.Background(colKeyword).Foreground(colBase)
					} else {
						st = st.Background(colSurface2)
					}
					break
				}
			}
			if ch == '\t' {
				fillRow(screen, sx, sy, sx+w, st)
			} else {
				screen.SetContent(sx, sy, displayRune(ch), nil, st)
			}
			col += w
		}

		// Selection continuing past the end of the line.
		if e.selection.contains(Point{X: len(line), Y: by}) {
			eol := textX + bufToDisp(line, len(line)) - offCol
			fillRow(screen, clamp(eol, textX, maxX), sy, maxX, base.Background(colSurface1))
		}
	}

	overlay := e.showHelp || e.showFuzzy || e.showTextSearch || e.showThemePicker || e.showDiff
	cursorShown := false
	if e.mode == modeEditor && !overlay {
		line := []rune(e.buffer[e.cursor.Y])
		cx := textX + bufToDisp(line, e.cursor.X) - bufToDisp(line, e.offset.X)
		cy := contentY + e.cursor.Y - e.offset.Y
		if cx >= textX && cx < maxX && cy >= contentY && cy < contentY+contentH {
			screen.ShowCursor(cx, cy)
			cursorShown = true
		}
	}
	if !cursorShown && e.inputMode == inputNone {
		screen.HideCursor()
	}

	switch {
	case e.showHelp:
		e.drawHelp(screen)
	case e.showFuzzy:
		e.drawFuzzyFinder(screen)
	case e.showTextSearch:
		e.drawTextSearch(screen)
	case e.showThemePicker:
		e.drawThemePicker(screen)
	case e.showDiff:
		e.drawDiffView(screen)
	}
	return x, y, width, height
}

func (e *Editor) drawTabBar(screen tcell.Screen, x, y, width int) {
	fillRow(screen, x, y, x+width, tcell.StyleDefault.Background(colSurface0))
	e.tabHits = e.tabHits[:0]
	tx := x
	for i := e.tabOffset; i < len(e.openFiles); i++ {
		seg := " " + e.tabLabel(i) + " "
		w := textWidth(seg)
		if tx+w > x+width {
			break
		}
		bg, fg := colSurface0, colSubtext0
		if i == e.activeTab {
			bg, fg = colBlue, colBase
		}
		drawText(screen, tx, y, x+width, seg, tcell.StyleDefault.Background(bg).Foreground(fg))
		e.tabHits = append(e.tabHits, tabHit{tx, tx + w, i})
		tx += w + 1
	}
}

// ---------------------------------------------------------------------------
// Status bar

// shortenDir trims leading path components so dir fits in maxW columns.
func shortenDir(dir string, maxW int) string {
	if textWidth(dir) <= maxW {
		return dir
	}
	parts := strings.Split(strings.TrimSuffix(dir, "/"), "/")
	keep := ""
	for i := len(parts) - 1; i >= 0; i-- {
		cand := parts[i] + "/" + keep
		if textWidth(".../"+cand) > maxW {
			break
		}
		keep = cand
	}
	if keep == "" {
		return ""
	}
	return ".../" + keep
}

func (e *Editor) drawStatusBar(screen tcell.Screen, x, y, w int) {
	base := tcell.StyleDefault.Background(colSurface1)
	fillRow(screen, x, y, x+w, base)

	modeTag, modeSt := " EDITOR ", base.Foreground(colText)
	if e.mode == modeSidebar {
		modeTag, modeSt = " SIDEBAR ", tcell.StyleDefault.Background(colBlue).Foreground(colBase)
	}
	nameX := drawText(screen, x, y, x+w, modeTag, modeSt) + 1

	right := fmt.Sprintf("Ln %d/%d, Col %d ", e.cursor.Y+1, len(e.buffer), e.cursor.X+1)
	if e.git != nil && e.git.branch != "" {
		right = " @" + e.git.branch + "  " + right
	}
	rightX := x + w - textWidth(right)
	help := " F1 help "
	helpX := rightX - textWidth(help)
	limit := helpX - 1

	dirPart, filePart := "", "[No Name]"
	if e.filename != "" {
		p := e.displayPath(e.filename)
		if d := filepath.Dir(p); d != "." {
			dirPart = d + "/"
		}
		filePart = filepath.Base(p)
	}
	if e.modified {
		filePart += " •"
	}
	room := limit - nameX - textWidth(filePart)
	dirPart = shortenDir(dirPart, min(room, 40))
	nx := drawText(screen, nameX, y, limit, dirPart, base.Foreground(colSubtext0))
	nx = drawText(screen, nx, y, limit, filePart, base.Foreground(colText))

	if e.message != "" && time.Now().Before(e.msgUntil) {
		drawText(screen, nx+1, y, limit, " "+e.message+" ", tcell.StyleDefault.Background(colGreen).Foreground(colBase))
	}
	drawText(screen, helpX, y, rightX, help, base.Foreground(colGreen))
	drawText(screen, rightX, y, x+w, right, base.Foreground(colSubtext0))
}

// ---------------------------------------------------------------------------
// Overlays

func (e *Editor) drawHelp(screen tcell.Screen) {
	w, h := screen.Size()
	boxW := min(64, w-8)
	boxH := max(10, h-8)
	boxX := (w - boxW) / 2
	boxY := (h - boxH) / 2
	drawBox(screen, boxX, boxY, boxW, boxH, colSurface0)

	maxLines := boxH - 2
	maxOff := max(0, len(e.helpLines)-maxLines)
	e.helpOffset = clamp(e.helpOffset, 0, maxOff)

	for i := 0; i < maxLines && i+e.helpOffset < len(e.helpLines); i++ {
		line := e.helpLines[i+e.helpOffset]
		trim := strings.TrimSpace(line)
		fg := colText
		switch {
		case trim == "KEYBOARD SHORTCUTS":
			fg = colBlue
		case strings.HasPrefix(trim, "─"):
			fg = colOverlay0
		case strings.Contains(line, "scroll"):
			fg = colSubtext0
		case strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "    ") && trim != "":
			fg = colGreen
		}
		drawText(screen, boxX+1, boxY+1+i, boxX+boxW-1, line, tcell.StyleDefault.Background(colSurface0).Foreground(fg))
	}

	if maxOff > 0 {
		scroll := fmt.Sprintf(" %d/%d ", e.helpOffset+1, maxOff+1)
		drawText(screen, boxX+boxW-2-textWidth(scroll), boxY+boxH-1, boxX+boxW-1, scroll,
			tcell.StyleDefault.Background(colSurface0).Foreground(colSubtext0))
	}
}

func (e *Editor) drawFuzzyFinder(screen tcell.Screen) {
	w, h := screen.Size()
	count := min(len(e.fuzzyResults), fuzzyRows)
	boxW := max(20, w-4)
	boxH := max(4, count+3)
	boxX := (w - boxW) / 2
	boxY := max(0, h-boxH-2)
	drawBox(screen, boxX, boxY, boxW, boxH, colSurface0)

	innerX, innerEnd := boxX+1, boxX+boxW-1
	bgSt := tcell.StyleDefault.Background(colSurface0)
	drawText(screen, innerX, boxY+1, innerEnd, "> "+e.fuzzyQuery, bgSt.Foreground(colGreen))

	maxW := innerEnd - innerX
	for i := 0; i < count && i+e.fuzzyOff < len(e.fuzzyResults); i++ {
		r := e.fuzzyResults[i+e.fuzzyOff]
		sy := boxY + 2 + i
		bg, hl := colSurface0, colText
		if i+e.fuzzyOff == e.fuzzyIdx {
			bg, hl = colBlue, colBase
		}
		muted := tcell.StyleDefault.Background(bg).Foreground(colOverlay0)
		match := tcell.StyleDefault.Background(bg).Foreground(hl)

		runes := []rune(r.path)
		skip := 0
		sx := innerX
		if textWidth(r.path) > maxW {
			// Drop leading runes until the rest fits after "...".
			for skip < len(runes) && textWidth(string(runes[skip:])) > maxW-3 {
				skip++
			}
			sx = drawText(screen, sx, sy, innerEnd, "...", muted)
		}
		mi := 0
		for j := skip; j < len(runes); j++ {
			for mi < len(r.matches) && r.matches[mi] < j {
				mi++
			}
			st := muted
			if mi < len(r.matches) && r.matches[mi] == j {
				st = match
			}
			sx = drawText(screen, sx, sy, innerEnd, string(runes[j]), st)
		}
		fillRow(screen, sx, sy, innerEnd, muted)
	}
	drawScrollThumb(screen, boxX+boxW-1, boxY+2, boxH-3, e.fuzzyOff, count, len(e.fuzzyResults), colSurface0)
}

func (e *Editor) drawTextSearch(screen tcell.Screen) {
	w, h := screen.Size()
	visible := min(len(e.textSearchResults), e.textSearchRowCount())
	boxH := min(h-2, visible*textCardRows+3)
	boxW := max(40, w-4)
	boxX := (w - boxW) / 2
	boxY := max(0, h-boxH-2)
	drawBox(screen, boxX, boxY, boxW, boxH, colSurface0)

	bgSt := tcell.StyleDefault.Background(colSurface0)
	query := "> " + e.textSearchQuery
	if e.textSearchLoading {
		query += "   (indexing…)"
	}
	drawText(screen, boxX+1, boxY+1, boxX+boxW-1, query, bgSt.Foreground(colGreen))

	// Keep the selection visible (the window size depends on the screen).
	listMove(&e.textSearchIdx, &e.textSearchOff, 0, len(e.textSearchResults), max(1, visible))

	cardX := boxX + 1
	cardW := boxW - 4 // card spans cardX .. cardX+cardW-1
	textX, textEnd := cardX+1, cardX+cardW-1
	textW := textEnd - textX
	queryLen := len([]rune(e.textSearchQuery))
	curY := boxY + 2

	for i := 0; i < visible && i+e.textSearchOff < len(e.textSearchResults); i++ {
		idx := i + e.textSearchOff
		r := e.textSearchResults[idx]
		isSel := idx == e.textSearchIdx
		borderSt := bgSt.Foreground(colOverlay0)
		if isSel {
			borderSt = bgSt.Foreground(colBlue)
		}

		hOff := 0
		if isSel {
			if e.textSearchHOffIdx != idx {
				// Auto-scroll so the match is in view; Left/Right adjust it afterwards.
				lineLen := len([]rune(r.line))
				e.textSearchHOff = clamp(r.matchCol-textW/3, 0, max(0, lineLen-textW))
				e.textSearchHOffIdx = idx
			}
			hOff = e.textSearchHOff
		}

		// Top border with the file label.
		screen.SetContent(cardX, curY, '┌', nil, borderSt)
		lx := drawText(screen, textX, curY, textEnd, r.filePath+":"+strconv.Itoa(r.lineNum), borderSt)
		for ; lx < textEnd; lx++ {
			screen.SetContent(lx, curY, '─', nil, borderSt)
		}
		screen.SetContent(textEnd, curY, '┐', nil, borderSt)
		curY++

		drawLine := func(text string, matchCol int) {
			screen.SetContent(cardX, curY, '│', nil, borderSt)
			runes := []rune(text)
			sx := textX
			for j := hOff; j < len(runes); j++ {
				st := bgSt.Foreground(colSubtext0)
				if matchCol >= 0 {
					st = bgSt.Foreground(colText)
					if j >= matchCol && j < matchCol+queryLen {
						st = tcell.StyleDefault.Background(colKeyword).Foreground(colBase)
					}
				}
				ch := runes[j]
				if ch == '\t' {
					ch = ' '
				}
				next := drawText(screen, sx, curY, textEnd, string(ch), st)
				if next == sx {
					break
				}
				sx = next
			}
			fillRow(screen, sx, curY, textEnd, bgSt)
			screen.SetContent(textEnd, curY, '│', nil, borderSt)
			curY++
		}

		before := ""
		if len(r.before) > 0 {
			before = r.before[len(r.before)-1]
		}
		after := ""
		if len(r.after) > 0 {
			after = r.after[0]
		}
		drawLine(before, -1)
		drawLine(r.line, r.matchCol)
		drawLine(after, -1)

		screen.SetContent(cardX, curY, '└', nil, borderSt)
		for bx := textX; bx < textEnd; bx++ {
			screen.SetContent(bx, curY, '─', nil, borderSt)
		}
		screen.SetContent(textEnd, curY, '┘', nil, borderSt)
		curY++
	}
	drawScrollThumb(screen, boxX+boxW-1, boxY+2, boxH-3, e.textSearchOff, visible, len(e.textSearchResults), colSurface0)
}

func (e *Editor) drawThemePicker(screen tcell.Screen) {
	w, h := screen.Size()
	rows := e.themePickerRowCount()
	boxH := min(h-2, rows+4)
	boxW := min(40, w-4)
	boxX := (w - boxW) / 2
	boxY := (h - boxH) / 2
	drawBox(screen, boxX, boxY, boxW, boxH, colSurface0)

	bgSt := tcell.StyleDefault.Background(colSurface0)
	innerEnd := boxX + boxW - 1
	drawText(screen, boxX+1, boxY+1, innerEnd, " Themes ", bgSt.Foreground(colBlue))

	listMove(&e.themePickerIdx, &e.themePickerOff, 0, len(themes), rows)
	for i := 0; i < rows && i+e.themePickerOff < len(themes); i++ {
		idx := i + e.themePickerOff
		st := bgSt.Foreground(colText)
		if idx == e.themePickerIdx {
			st = tcell.StyleDefault.Background(colBlue).Foreground(colBase)
		}
		sy := boxY + 2 + i
		end := drawText(screen, boxX+1, sy, innerEnd, themes[idx].Name, st)
		fillRow(screen, end, sy, innerEnd, st)
	}
	drawScrollThumb(screen, innerEnd, boxY+2, rows, e.themePickerOff, rows, len(themes), colSurface0)

	drawText(screen, boxX+1, boxY+boxH-1, innerEnd, "↑↓ browse  ·  Enter select  ·  Esc cancel", bgSt.Foreground(colSubtext0))
}

func (e *Editor) drawDiffView(screen tcell.Screen) {
	w, h := screen.Size()
	boxW := max(40, w-4)
	boxH := max(10, h-4)
	boxX, boxY := 2, 2
	drawBox(screen, boxX, boxY, boxW, boxH, colSurface0)

	bgSt := tcell.StyleDefault.Background(colSurface0)
	drawText(screen, boxX+1, boxY, boxX+boxW-1, " DIFF ", bgSt.Foreground(colBlue))

	contentH := boxH - 2
	innerX, innerEnd := boxX+1, boxX+boxW-1
	lineY := boxY + 1
	for i := e.diffOff; i < len(e.diffLines) && lineY < boxY+boxH-1; i++ {
		dl := e.diffLines[i]
		bg := colSurface0
		if dl.hunkIdx == e.diffIdx {
			bg = colSurface1
		}
		st := tcell.StyleDefault.Background(bg)
		prefix, fg := "  ", colText
		switch dl.op {
		case '-':
			prefix, fg = "- ", colRed
		case '+':
			prefix, fg = "+ ", colGreen
		}
		x := drawText(screen, innerX, lineY, innerEnd, prefix, st.Foreground(fg))
		x = drawText(screen, x, lineY, innerEnd, strings.ReplaceAll(dl.text, "\t", "    "), st.Foreground(fg))
		fillRow(screen, x, lineY, innerEnd, st)
		lineY++
	}
	drawScrollThumb(screen, boxX+boxW-1, boxY+1, contentH, e.diffOff, contentH, len(e.diffLines), colSurface0)

	help := fmt.Sprintf(" %d/%d  ·  ↑↓ hunk  ·  Enter revert  ·  Esc close ", e.diffIdx+1, len(e.diffHunks))
	drawText(screen, boxX+1, boxY+boxH-1, innerEnd, help, bgSt.Foreground(colSubtext0))
}

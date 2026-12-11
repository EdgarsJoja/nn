package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/go-git/go-git/v5"
)

type gitInfo struct {
	root   string
	branch string
	status git.Status
	repo   *git.Repository
}

type editOp struct {
	op           byte // '=', '-', '+'
	aLine, bLine int  // line index in headLines / buffer
}

type diffLine struct {
	op      byte // ' ', '+', '-'
	text    string
	oldNum  int // 1-indexed line in HEAD, 0 for added lines
	newNum  int // 1-indexed line in buffer, 0 for deleted
	hunkIdx int // index into diffHunks
}

type diffHunk struct {
	oldStart, oldEnd int // 0-indexed range in headLines
	newStart, newEnd int // 0-indexed range in buffer
	lines            []diffLine
}

// maxDiffD bounds the edit distance the Myers search explores. Beyond it the
// remaining region is reported as fully replaced.
const maxDiffD = 1000

// myersDiff returns the edit script turning a into b. Common prefix and
// suffix are matched directly, so a small edit in a large file is cheap.
func myersDiff(a, b []string) []editOp {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}

	ops := make([]editOp, 0, max(len(a), len(b)))
	for i := 0; i < pre; i++ {
		ops = append(ops, editOp{op: '=', aLine: i, bLine: i})
	}
	for _, op := range myersCore(a[pre:len(a)-suf], b[pre:len(b)-suf]) {
		op.aLine += pre
		op.bLine += pre
		ops = append(ops, op)
	}
	for i := 0; i < suf; i++ {
		ops = append(ops, editOp{op: '=', aLine: len(a) - suf + i, bLine: len(b) - suf + i})
	}
	return ops
}

// replaceAll is the edit script that deletes all of a and inserts all of b.
func replaceAll(n, m int) []editOp {
	ops := make([]editOp, 0, n+m)
	for i := 0; i < n; i++ {
		ops = append(ops, editOp{op: '-', aLine: i})
	}
	for j := 0; j < m; j++ {
		ops = append(ops, editOp{op: '+', bLine: j})
	}
	return ops
}

func myersCore(a, b []string) []editOp {
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		return replaceAll(n, m)
	}
	maxD := min(n+m, maxDiffD)
	offset := maxD + 1
	v := make([]int, 2*offset+1)
	// trace[d] holds v[-d..d] after step d.
	var trace [][]int

	for d := 0; d <= maxD; d++ {
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[k-1+offset] < v[k+1+offset]) {
				x = v[k+1+offset]
			} else {
				x = v[k-1+offset] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[k+offset] = x
			if x >= n && y >= m {
				trace = append(trace, append([]int(nil), v[offset-d:offset+d+1]...))
				return myersBacktrack(trace, n, m)
			}
		}
		trace = append(trace, append([]int(nil), v[offset-d:offset+d+1]...))
	}
	return replaceAll(n, m)
}

func myersBacktrack(trace [][]int, n, m int) []editOp {
	var ops []editOp
	x, y := n, m
	at := func(d, k int) int { return trace[d][k+d] }

	for d := len(trace) - 1; d >= 1; d-- {
		k := x - y
		var prevK int
		deletion := false
		if k == -d || (k != d && at(d-1, k-1) < at(d-1, k+1)) {
			prevK = k + 1
		} else {
			prevK = k - 1
			deletion = true
		}
		prevX := at(d-1, prevK)
		prevY := prevX - prevK

		for x > prevX && y > prevY {
			x--
			y--
			ops = append(ops, editOp{op: '=', aLine: x, bLine: y})
		}
		if deletion {
			x--
			ops = append(ops, editOp{op: '-', aLine: x})
		} else {
			y--
			ops = append(ops, editOp{op: '+', bLine: y})
		}
	}
	for x > 0 && y > 0 {
		x--
		y--
		ops = append(ops, editOp{op: '=', aLine: x, bLine: y})
	}

	for i, j := 0, len(ops)-1; i < j; i, j = i+1, j-1 {
		ops[i], ops[j] = ops[j], ops[i]
	}
	return ops
}

// splitHead splits HEAD file content into lines, normalizing CRLF.
func splitHead(content string) []string {
	if content == "" {
		return nil
	}
	return strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
}

// diffBuffer drops the buffer's trailing empty line when HEAD has no
// trailing newline, so a final newline alone is not reported as a change.
func diffBuffer(headLines, buffer []string) []string {
	if len(buffer) > 0 && buffer[len(buffer)-1] == "" && len(headLines) > 0 && headLines[len(headLines)-1] != "" {
		return buffer[:len(buffer)-1]
	}
	return buffer
}

func computeDiff(headLines, buffer []string) []diffHunk {
	buf := diffBuffer(headLines, buffer)
	ops := myersDiff(headLines, buf)

	const contextLines = 2
	headLine, bufLine := 0, 0
	var hunks []diffHunk

	for i := 0; i < len(ops); {
		if ops[i].op == '=' {
			headLine++
			bufLine++
			i++
			continue
		}

		hunkIdx := len(hunks)
		var hunk diffHunk
		ctxBefore := 0
		for ctxBefore < contextLines && i-ctxBefore-1 >= 0 && ops[i-ctxBefore-1].op == '=' {
			ctxBefore++
		}
		for c := ctxBefore; c > 0; c-- {
			op := ops[i-c]
			hunk.lines = append(hunk.lines, diffLine{op: ' ', text: headLines[op.aLine], oldNum: op.aLine + 1, newNum: op.bLine + 1, hunkIdx: hunkIdx})
		}
		hunk.oldStart = headLine - ctxBefore
		hunk.newStart = bufLine - ctxBefore

		for ; i < len(ops) && ops[i].op != '='; i++ {
			op := ops[i]
			if op.op == '-' {
				hunk.lines = append(hunk.lines, diffLine{op: '-', text: headLines[op.aLine], oldNum: op.aLine + 1, hunkIdx: hunkIdx})
				headLine++
			} else {
				hunk.lines = append(hunk.lines, diffLine{op: '+', text: buf[op.bLine], newNum: op.bLine + 1, hunkIdx: hunkIdx})
				bufLine++
			}
		}

		ctxAfter := 0
		for ctxAfter < contextLines && i+ctxAfter < len(ops) && ops[i+ctxAfter].op == '=' {
			op := ops[i+ctxAfter]
			hunk.lines = append(hunk.lines, diffLine{op: ' ', text: headLines[op.aLine], oldNum: op.aLine + 1, newNum: op.bLine + 1, hunkIdx: hunkIdx})
			ctxAfter++
		}
		hunk.oldEnd = headLine
		hunk.newEnd = bufLine
		headLine += ctxAfter
		bufLine += ctxAfter
		i += ctxAfter
		hunks = append(hunks, hunk)
	}
	return hunks
}

// computeLineStat marks each buffer line: ' ' unchanged, '+' added, '~' changed.
func computeLineStat(headLines, buffer []string) []byte {
	buf := diffBuffer(headLines, buffer)
	stat := make([]byte, len(buf))
	for i := range stat {
		stat[i] = '+'
	}
	ops := myersDiff(headLines, buf)
	for i := 0; i < len(ops); {
		if ops[i].op == '=' {
			stat[ops[i].bLine] = ' '
			i++
			continue
		}
		j, hasDelete := i, false
		for ; j < len(ops) && ops[j].op != '='; j++ {
			hasDelete = hasDelete || ops[j].op == '-'
		}
		if hasDelete {
			for k := i; k < j; k++ {
				if ops[k].op == '+' {
					stat[ops[k].bLine] = '~'
				}
			}
		}
		i = j
	}
	return stat
}

// gitDirForActive returns the directory used to locate the repository.
func (e *Editor) gitDirForActive() string {
	if p := e.activeFile().path(); p != "" {
		if abs, err := filepath.Abs(p); err == nil {
			return filepath.Dir(abs)
		}
	}
	return e.sidebarDir
}

func loadGitInfo(dir string) *gitInfo {
	repo, err := git.PlainOpenWithOptions(dir, &git.PlainOpenOptions{DetectDotGit: true})
	if err != nil {
		return nil
	}
	ref, err := repo.Head()
	if err != nil {
		return nil
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil
	}
	status, err := wt.Status()
	if err != nil {
		return nil
	}
	return &gitInfo{
		root:   wt.Filesystem.Root(),
		branch: ref.Name().Short(),
		status: status,
		repo:   repo,
	}
}

// refreshGit reloads repository status in the background (worktree status
// can take a while in large repositories) and then updates the active tab.
func (e *Editor) refreshGit() {
	if e.gitBusy {
		e.gitPending = true
		return
	}
	e.gitBusy = true
	dir := e.gitDirForActive()
	go func() {
		info := loadGitInfo(dir)
		e.app.QueueUpdateDraw(func() {
			e.gitBusy = false
			e.git = info
			e.updateGitFileInfo()
			if e.gitPending {
				e.gitPending = false
				e.refreshGit()
			}
		})
	}()
}

// refreshGitTab updates git info for the active tab, reloading the
// repository only if the file lies outside the current one.
func (e *Editor) refreshGitTab() {
	dir := e.gitDirForActive()
	if e.git != nil && isWithin(e.git.root, dir) {
		e.updateGitFileInfo()
		return
	}
	e.refreshGit()
}

func isWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// gitRel returns path relative to the repository root, slash-separated.
func (e *Editor) gitRel(path string) (string, bool) {
	if e.git == nil {
		return "", false
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(e.git.root, abs)
	if err != nil {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// updateGitFileInfo loads the active file's HEAD version and line stats.
func (e *Editor) updateGitFileInfo() {
	tab := e.activeFile()
	tab.inHead = false
	tab.headLines = nil
	tab.gitLineStat = nil
	if e.git == nil || tab.path() == "" {
		return
	}
	relPath, ok := e.gitRel(tab.path())
	if !ok || !isWithin(e.git.root, filepath.Join(e.git.root, relPath)) {
		return
	}
	ref, err := e.git.repo.Head()
	if err != nil {
		return
	}
	e.git.branch = ref.Name().Short()

	content, found := "", false
	if commit, err := e.git.repo.CommitObject(ref.Hash()); err == nil {
		if tree, err := commit.Tree(); err == nil {
			if blob, err := tree.File(relPath); err == nil {
				if c, err := blob.Contents(); err == nil {
					content, found = c, true
				}
			}
		}
	}
	if !found {
		if _, inStatus := e.git.status[relPath]; inStatus {
			// Untracked or newly added: every line is new.
			tab.gitLineStat = computeLineStat(nil, e.buffer)
		}
		return
	}
	tab.inHead = true
	tab.headLines = splitHead(content)
	tab.gitLineStat = computeLineStat(tab.headLines, e.buffer)
}

func (e *Editor) updateGitLineStat() {
	tab := e.activeFile()
	if e.git == nil || (!tab.inHead && tab.gitLineStat == nil) {
		return
	}
	tab.gitLineStat = computeLineStat(tab.headLines, e.buffer)
}

// activeGitState returns the active file's repository-relative path and
// whether its buffer differs from HEAD. Computed once per sidebar draw.
func (e *Editor) activeGitState() (string, bool) {
	tab := e.activeFile()
	if e.git == nil || tab.path() == "" {
		return "", false
	}
	rel, ok := e.gitRel(tab.path())
	if !ok {
		return "", false
	}
	for _, st := range tab.gitLineStat {
		if st != ' ' {
			return rel, true
		}
	}
	return rel, false
}

func (e *Editor) sidebarGitColor(name, activeRel string, activeDirty bool) (tcell.Color, bool) {
	if e.git == nil || e.git.status == nil {
		return 0, false
	}
	rel, err := filepath.Rel(e.git.root, filepath.Join(e.sidebarDir, name))
	if err != nil {
		return 0, false
	}
	rel = filepath.ToSlash(rel)

	s, ok := e.git.status[rel]
	if ok && (s.Worktree == git.Untracked || s.Staging == git.Untracked) {
		return colRed, true
	}
	// Unsaved or uncommitted edits in the open file.
	if activeDirty && rel == activeRel {
		return colNumber, true
	}
	if !ok {
		return 0, false
	}
	switch {
	case s.Worktree == git.Modified || s.Staging == git.Modified:
		return colNumber, true
	case s.Worktree == git.Added || s.Staging == git.Added:
		return colGreen, true
	case s.Worktree == git.Deleted || s.Staging == git.Deleted:
		return colRed, true
	}
	return 0, false
}

func (e *Editor) cmdDiff() {
	if e.filename == "" {
		e.msg("diff: no file")
		return
	}
	if !e.activeFile().inHead {
		e.msg("diff: no committed version to compare against")
		return
	}
	e.cancelInput()
	if !e.recomputeDiff() {
		e.msg("diff: no changes")
		return
	}
	e.diffIdx = 0
	e.diffOff = 0
	e.showDiff = true
	e.setMode(modeEditor)
	e.msg(fmt.Sprintf("diff: %d hunk(s)", len(e.diffHunks)))
}

// recomputeDiff rebuilds the hunk list and reports whether there are changes.
func (e *Editor) recomputeDiff() bool {
	e.diffHunks = computeDiff(e.activeFile().headLines, e.buffer)
	e.diffLines = nil
	for _, h := range e.diffHunks {
		e.diffLines = append(e.diffLines, h.lines...)
	}
	return len(e.diffHunks) > 0
}

func (e *Editor) diffRevertHunk() {
	tab := e.activeFile()
	if e.diffIdx < 0 || e.diffIdx >= len(e.diffHunks) || !tab.inHead {
		return
	}
	hunk := e.diffHunks[e.diffIdx]
	oldLines := tab.headLines[hunk.oldStart:hunk.oldEnd]

	e.saveUndoState(opNone)
	newBuf := make([]string, 0, len(e.buffer)-(hunk.newEnd-hunk.newStart)+len(oldLines))
	newBuf = append(newBuf, e.buffer[:hunk.newStart]...)
	newBuf = append(newBuf, oldLines...)
	newBuf = append(newBuf, e.buffer[hunk.newEnd:]...)
	if len(newBuf) == 0 {
		newBuf = []string{""}
	}
	e.buffer = newBuf
	e.selection = Selection{}
	e.cursorInBounds()
	e.setModified()

	if !e.recomputeDiff() {
		e.showDiff = false
		e.msg("diff: all hunks reverted")
		return
	}
	e.diffIdx = min(e.diffIdx, len(e.diffHunks)-1)
	e.diffScrollToHunk()
}

// diffScrollToHunk scrolls so the selected hunk starts at the top.
func (e *Editor) diffScrollToHunk() {
	for i, dl := range e.diffLines {
		if dl.hunkIdx == e.diffIdx {
			e.diffOff = i
			return
		}
	}
}

func (e *Editor) diffUp() {
	e.diffIdx = max(0, e.diffIdx-1)
	e.diffScrollToHunk()
}

func (e *Editor) diffDown() {
	e.diffIdx = min(len(e.diffHunks)-1, e.diffIdx+1)
	e.diffScrollToHunk()
}

func (e *Editor) diffScrollTo(off int) {
	if len(e.diffLines) == 0 {
		return
	}
	e.diffOff = clamp(off, 0, len(e.diffLines)-1)
	e.diffIdx = e.diffLines[e.diffOff].hunkIdx
}

func (e *Editor) diffPgUp()         { e.diffScrollTo(e.diffOff - e.diffRowCount()) }
func (e *Editor) diffPgDn()         { e.diffScrollTo(e.diffOff + e.diffRowCount()) }
func (e *Editor) diffHome()         { e.diffScrollTo(0) }
func (e *Editor) diffEnd()          { e.diffScrollTo(len(e.diffLines) - 1) }
func (e *Editor) diffRowCount() int { _, h := e.screenSize(); return max(8, h-6) }

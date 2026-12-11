package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	fuzzyRows         = 12      // visible rows in the fuzzy finder
	maxFuzzyFiles     = 200000  // stop scanning after this many files
	maxFuzzyResults   = 200     // results kept per query
	maxTextResults    = 100     // results kept per text search
	maxSearchFileSize = 2 << 20 // skip larger files in text search
)

// ---------------------------------------------------------------------------
// Case-insensitive matching on rune columns

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func lowerRunes(s string) []rune {
	r := []rune(s)
	for i := range r {
		r[i] = unicode.ToLower(r[i])
	}
	return r
}

// foldIndices returns the rune columns of case-insensitive matches of query in
// line (overlapping matches included). With first set it stops after one.
func foldIndices(line, query string, first bool) []int {
	if query == "" {
		return nil
	}
	var out []int
	if isASCII(line) && isASCII(query) {
		l, q := strings.ToLower(line), strings.ToLower(query)
		for start := 0; ; {
			i := strings.Index(l[start:], q)
			if i < 0 {
				break
			}
			out = append(out, start+i)
			if first {
				break
			}
			start += i + 1
		}
		return out
	}
	l, q := lowerRunes(line), lowerRunes(query)
outer:
	for i := 0; i+len(q) <= len(l); i++ {
		for j := range q {
			if l[i+j] != q[j] {
				continue outer
			}
		}
		out = append(out, i)
		if first {
			break
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// In-buffer search (Ctrl+F)

func (e *Editor) cmdSearch() {
	e.searchOrigin = e.cursor
	e.showInput(inputSearch, "search: ")
}

func (e *Editor) findMatches(query string) []Point {
	if query == "" {
		return nil
	}
	var matches []Point
	for y, line := range e.buffer {
		for _, x := range foldIndices(line, query, false) {
			matches = append(matches, Point{X: x, Y: y})
		}
	}
	return matches
}

// updateSearch re-runs the search and jumps to the first match at or after
// the position where the search started.
func (e *Editor) updateSearch(query string) {
	e.searchQuery = query
	e.searchMatches = e.findMatches(query)
	e.searchIdx = 0
	if len(e.searchMatches) == 0 {
		e.cursor = e.searchOrigin
		e.cursorInBounds()
		e.scrollCursor()
		return
	}
	for i, m := range e.searchMatches {
		if !m.before(e.searchOrigin) {
			e.searchIdx = i
			break
		}
	}
	e.jumpToMatch()
}

func (e *Editor) jumpToMatch() {
	e.cursor = e.searchMatches[e.searchIdx]
	e.cursorInBounds()
	e.scrollCursor()
}

func (e *Editor) searchPrev() {
	if n := len(e.searchMatches); n > 0 {
		e.searchIdx = (e.searchIdx - 1 + n) % n
		e.jumpToMatch()
	}
}

func (e *Editor) searchNext() {
	if n := len(e.searchMatches); n > 0 {
		e.searchIdx = (e.searchIdx + 1) % n
		e.jumpToMatch()
	}
}

func (e *Editor) clearSearch() {
	e.searchQuery = ""
	e.searchMatches = nil
	e.searchIdx = 0
}

// ---------------------------------------------------------------------------
// Project file walking

var depDirNames = map[string]bool{
	"vendor": true, "node_modules": true, ".git": true, "__pycache__": true,
	".venv": true, "venv": true, ".tox": true, "env": true,
	"target": true, "build": true, "dist": true, ".next": true,
	"bower_components": true, "jspm_packages": true, ".dub": true,
}

// isDepPath reports whether a relative path lies inside a dependency or
// build output directory.
func isDepPath(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for _, p := range parts[:len(parts)-1] {
		if depDirNames[strings.ToLower(p)] {
			return true
		}
	}
	return false
}

var binaryExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".bmp": true, ".ico": true, ".webp": true,
	".mp3": true, ".wav": true, ".ogg": true, ".flac": true, ".aac": true, ".wma": true,
	".mp4": true, ".avi": true, ".mkv": true, ".mov": true, ".wmv": true, ".flv": true,
	".pdf": true, ".doc": true, ".docx": true, ".xls": true, ".xlsx": true, ".ppt": true, ".pptx": true,
	".zip": true, ".tar": true, ".gz": true, ".bz2": true, ".xz": true, ".7z": true, ".rar": true,
	".exe": true, ".dll": true, ".so": true, ".dylib": true, ".bin": true, ".o": true, ".a": true, ".lib": true,
	".db": true, ".sqlite": true, ".sqlite3": true, ".mdb": true,
	".ttf": true, ".otf": true, ".woff": true, ".woff2": true, ".eot": true,
	".pyc": true, ".pyo": true, ".class": true, ".jar": true, ".dex": true,
	".iso": true, ".img": true, ".dmg": true,
	".wasm": true,
	".dat":  true, ".pkl": true,
}

// walkProject calls fn with the slash-separated relative path of every
// regular file under root. .git is always skipped; dotfiles and dependency
// directories are skipped on request. It stops after limit files (0 = no limit).
func walkProject(root string, hideDotfiles, skipDeps bool, limit int, fn func(rel string)) {
	count := 0
	filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == root {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if name == ".git" ||
				(hideDotfiles && strings.HasPrefix(name, ".")) ||
				(skipDeps && depDirNames[strings.ToLower(name)]) {
				return filepath.SkipDir
			}
			return nil
		}
		if hideDotfiles && strings.HasPrefix(name, ".") {
			return nil
		}
		if !d.Type().IsRegular() && d.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		fn(filepath.ToSlash(rel))
		count++
		if limit > 0 && count >= limit {
			return filepath.SkipAll
		}
		return nil
	})
}

// ---------------------------------------------------------------------------
// Fuzzy file finder (Ctrl+P)

type fuzzyFileInfo struct {
	path  string
	lower []rune
	depth int
	dep   bool
}

type fuzzyResult struct {
	path    string
	score   int
	matches []int
	fileIdx int
}

func (e *Editor) cmdFuzzyFinder() {
	e.cancelInput()
	e.fuzzyIdx = 0
	e.fuzzyOff = 0
	e.fuzzyQuery = ""
	e.showFuzzy = true
	e.setMode(modeEditor)
	e.updateFuzzy("")
	if len(e.fuzzyFiles) == 0 {
		e.msg("fuzzy: scanning files…")
	}
	e.scanFilesAsync()
}

// scanFilesAsync refreshes the file list in the background. The previous
// list stays usable until the scan completes.
func (e *Editor) scanFilesAsync() {
	if e.fuzzyScanning {
		return
	}
	e.fuzzyScanning = true
	root, hide := e.initialDir, e.hideDotfiles
	go func() {
		var files []fuzzyFileInfo
		walkProject(root, hide, false, maxFuzzyFiles, func(rel string) {
			files = append(files, fuzzyFileInfo{
				path:  rel,
				lower: []rune(strings.ToLower(rel)),
				depth: strings.Count(rel, "/"),
				dep:   isDepPath(rel),
			})
		})
		sort.Slice(files, func(i, j int) bool { return files[i].path < files[j].path })
		e.app.QueueUpdateDraw(func() {
			e.fuzzyScanning = false
			e.fuzzyFiles = files
			if e.showFuzzy {
				e.fuzzyPrevQuery = ""
				e.fuzzyPrevCandidates = nil
				e.updateFuzzy(e.fuzzyQuery)
			}
		})
	}()
}

func (e *Editor) fuzzyCancel() {
	e.showFuzzy = false
	e.fuzzyResults = nil
	e.fuzzyQuery = ""
	e.fuzzyPrevQuery = ""
	e.fuzzyPrevCandidates = nil
	e.msg("")
}

func fuzzyScore(q []rune, f *fuzzyFileInfo) (int, []int, bool) {
	if len(q) == 0 {
		return 0, nil, true
	}
	t := f.lower
	bestScore := -1
	var bestMatches []int
	for start := 0; start < len(t); start++ {
		if t[start] != q[0] {
			continue
		}
		score, match := matchFrom(q, t, start)
		if score < 0 {
			continue
		}
		score, match = optimizeMatches(q, t, match)
		if score > bestScore {
			bestScore = score
			bestMatches = match
		}
	}
	if bestScore < 0 {
		return 0, nil, false
	}
	bestScore -= f.depth * 10
	if f.dep {
		bestScore -= 100
	}
	return bestScore, bestMatches, true
}

// optimizeMatches shifts matched positions right when that improves the
// score (e.g. to land on a word start or join a run).
func optimizeMatches(q, t []rune, m []int) (int, []int) {
	improved := true
	for improved {
		improved = false
		for i := len(m) - 1; i >= 0; i-- {
			cur := m[i]
			nextBound := len(t)
			if i+1 < len(m) {
				nextBound = m[i+1]
			}
			shift := -1
			for try := cur + 1; try < nextBound; try++ {
				if t[try] == q[i] {
					shift = try
					break
				}
			}
			if shift < 0 {
				continue
			}
			oldScore := scoreMatches(t, m)
			m[i] = shift
			if scoreMatches(t, m) > oldScore {
				improved = true
			} else {
				m[i] = cur
			}
		}
	}
	return scoreMatches(t, m), m
}

func scoreMatches(t []rune, m []int) int {
	score := 0
	prev := -2
	gap := 0
	for _, ti := range m {
		if ti == prev+1 {
			score += 5
		} else {
			score++
		}
		if prev >= 0 && ti > prev+1 {
			gap += ti - prev - 1
		}
		if ti > 0 && t[ti-1] == '/' {
			score += 3
		}
		prev = ti
	}
	return score - gap
}

// matchFrom greedily matches q in t starting at start.
func matchFrom(q, t []rune, start int) (int, []int) {
	qi := 0
	var m []int
	for ti := start; ti < len(t) && qi < len(q); ti++ {
		if t[ti] == q[qi] {
			m = append(m, ti)
			qi++
		}
	}
	if qi != len(q) {
		return -1, nil
	}
	return scoreMatches(t, m), m
}

func (e *Editor) updateFuzzy(query string) {
	if query == "" {
		e.fuzzyResults = make([]fuzzyResult, len(e.fuzzyFiles))
		for i, f := range e.fuzzyFiles {
			e.fuzzyResults[i] = fuzzyResult{path: f.path, fileIdx: i}
		}
		e.fuzzyIdx = 0
		e.fuzzyOff = 0
		e.fuzzyPrevQuery = ""
		e.fuzzyPrevCandidates = nil
		if len(e.fuzzyFiles) > 0 {
			e.msg("fuzzy: " + strconv.Itoa(len(e.fuzzyFiles)) + " files")
		}
		return
	}

	isExtending := e.fuzzyPrevQuery != "" && strings.HasPrefix(query, e.fuzzyPrevQuery)
	e.fuzzyPrevQuery = query

	q := []rune(strings.ToLower(query))
	var results []fuzzyResult
	minScore := -1

	tryAdd := func(idx int) bool {
		fi := &e.fuzzyFiles[idx]
		s, m, ok := fuzzyScore(q, fi)
		if !ok {
			return false
		}
		if len(results) >= maxFuzzyResults && s < minScore {
			return true
		}
		pos := sort.Search(len(results), func(i int) bool {
			if results[i].score != s {
				return results[i].score < s
			}
			return results[i].path >= fi.path
		})
		results = append(results, fuzzyResult{})
		copy(results[pos+1:], results[pos:])
		results[pos] = fuzzyResult{path: fi.path, score: s, matches: m, fileIdx: idx}
		if len(results) > maxFuzzyResults {
			results = results[:maxFuzzyResults]
		}
		if len(results) >= maxFuzzyResults {
			minScore = results[maxFuzzyResults-1].score
		}
		return true
	}

	var matched []int
	if isExtending && len(e.fuzzyPrevCandidates) > 0 && len(e.fuzzyPrevCandidates) < 3000 {
		matched = make([]int, 0, len(e.fuzzyPrevCandidates))
		for _, idx := range e.fuzzyPrevCandidates {
			if tryAdd(idx) {
				matched = append(matched, idx)
			}
		}
	} else {
		matched = make([]int, 0, len(e.fuzzyFiles))
		for idx := range e.fuzzyFiles {
			if tryAdd(idx) {
				matched = append(matched, idx)
			}
		}
	}
	e.fuzzyPrevCandidates = matched

	e.fuzzyResults = results
	if e.fuzzyIdx >= len(e.fuzzyResults) {
		e.fuzzyIdx = 0
	}
	e.fuzzyOff = 0
	e.msg(fmt.Sprintf("fuzzy: %d matches for %q", len(matched), query))
}

func (e *Editor) fuzzyOpen() {
	if len(e.fuzzyResults) == 0 {
		e.msg("fuzzy: no matches to open")
		return
	}
	path := filepath.Join(e.initialDir, filepath.FromSlash(e.fuzzyResults[e.fuzzyIdx].path))
	e.fuzzyCancel()
	e.setMode(modeEditor)
	e.loadFile(path)
}

// listMove moves a list selection by delta and keeps it visible in a window
// of rows entries starting at *off.
func listMove(idx, off *int, delta, n, rows int) {
	if n == 0 {
		*idx, *off = 0, 0
		return
	}
	*idx = clamp(*idx+delta, 0, n-1)
	if *idx < *off {
		*off = *idx
	}
	if *idx >= *off+rows {
		*off = *idx - rows + 1
	}
}

func (e *Editor) fuzzyMove(delta int) {
	listMove(&e.fuzzyIdx, &e.fuzzyOff, delta, len(e.fuzzyResults), fuzzyRows)
}

// ---------------------------------------------------------------------------
// Text search across files (Ctrl+K)

type textFile struct {
	rel   string
	lines []string
}

type TextSearchResult struct {
	filePath string
	lineNum  int
	matchCol int // rune column
	line     string
	before   []string
	after    []string
}

func (e *Editor) cmdTextSearch() {
	if e.showTextSearch {
		return
	}
	e.cancelInput()
	e.textSearchQuery = ""
	e.textSearchResults = nil
	e.textSearchIdx = 0
	e.textSearchOff = 0
	e.textSearchHOff = 0
	e.textSearchHOffIdx = -1
	e.showTextSearch = true
	e.setMode(modeEditor)
	e.loadTextSearchFiles()
	e.msg("text search: indexing files…")
}

// loadTextSearchFiles reads all searchable files in the background.
func (e *Editor) loadTextSearchFiles() {
	e.textSearchGen++
	gen := e.textSearchGen
	e.textSearchFiles = nil
	e.textSearchLoading = true
	root, hide := e.initialDir, e.hideDotfiles
	go func() {
		var files []textFile
		walkProject(root, hide, true, 0, func(rel string) {
			if binaryExts[strings.ToLower(filepath.Ext(rel))] {
				return
			}
			full := filepath.Join(root, filepath.FromSlash(rel))
			fi, err := os.Stat(full)
			if err != nil || fi.Size() > maxSearchFileSize {
				return
			}
			data, err := os.ReadFile(full)
			if err != nil || isBinaryData(data) {
				return
			}
			content := strings.ReplaceAll(string(data), "\r\n", "\n")
			files = append(files, textFile{rel: rel, lines: strings.Split(content, "\n")})
		})
		e.app.QueueUpdateDraw(func() {
			if gen != e.textSearchGen || !e.showTextSearch {
				return
			}
			e.textSearchFiles = files
			e.textSearchLoading = false
			e.searchInFiles(e.textSearchQuery)
			if e.textSearchQuery == "" {
				e.msg(fmt.Sprintf("text search: %d files indexed", len(files)))
			}
		})
	}()
}

func (e *Editor) searchInFiles(query string) {
	e.textSearchQuery = query
	e.textSearchHOffIdx = -1
	e.textSearchResults = nil
	e.textSearchOff = 0
	if query == "" || e.textSearchLoading {
		e.textSearchIdx = 0
		return
	}

	var results []TextSearchResult
search:
	for _, f := range e.textSearchFiles {
		for y, line := range f.lines {
			m := foldIndices(line, query, true)
			if len(m) == 0 {
				continue
			}
			before := append([]string(nil), f.lines[max(0, y-3):y]...)
			after := append([]string(nil), f.lines[y+1:min(len(f.lines), y+4)]...)
			results = append(results, TextSearchResult{
				filePath: f.rel,
				lineNum:  y + 1,
				matchCol: m[0],
				line:     line,
				before:   before,
				after:    after,
			})
			if len(results) >= maxTextResults {
				break search
			}
		}
	}

	e.textSearchResults = results
	if e.textSearchIdx >= len(results) {
		e.textSearchIdx = 0
	}
	e.msg(fmt.Sprintf("text search: %d matches", len(results)))
}

func (e *Editor) debounceTextSearch() {
	if e.textSearchTimer != nil {
		e.textSearchTimer.Stop()
	}
	if e.textSearchQuery == "" {
		e.searchInFiles("")
		return
	}
	e.textSearchTimer = time.AfterFunc(150*time.Millisecond, func() {
		e.app.QueueUpdateDraw(func() {
			if e.showTextSearch {
				e.searchInFiles(e.textSearchQuery)
			}
		})
	})
}

func (e *Editor) textSearchOpen() {
	if len(e.textSearchResults) == 0 {
		e.msg("text search: no matches")
		return
	}
	r := e.textSearchResults[e.textSearchIdx]
	path := filepath.Join(e.initialDir, filepath.FromSlash(r.filePath))
	if !e.loadFile(path) {
		return
	}
	e.textSearchCancel()
	e.setMode(modeEditor)
	e.selection = Selection{}
	e.cursor = Point{X: r.matchCol, Y: r.lineNum - 1}
	e.cursorInBounds()
	e.centerOnCursor()
}

func (e *Editor) textSearchCancel() {
	if e.textSearchTimer != nil {
		e.textSearchTimer.Stop()
		e.textSearchTimer = nil
	}
	e.textSearchGen++ // drop any in-flight indexing
	e.showTextSearch = false
	e.textSearchResults = nil
	e.textSearchFiles = nil
	e.textSearchLoading = false
	e.textSearchQuery = ""
	e.msg("")
}

func (e *Editor) textSearchMove(delta int) {
	listMove(&e.textSearchIdx, &e.textSearchOff, delta, len(e.textSearchResults), e.textSearchRowCount())
}

// textSearchRowCount is the number of result cards that fit on screen.
func (e *Editor) textSearchRowCount() int {
	_, h := e.screenSize()
	return max(1, (h-5)/textCardRows)
}

// textSearchVisibleWidth is the number of text columns inside a result card.
func (e *Editor) textSearchVisibleWidth() int {
	w, _ := e.screenSize()
	return max(40, w-4) - 6
}

func (e *Editor) textSearchScroll(delta int) {
	if e.textSearchIdx < 0 || e.textSearchIdx >= len(e.textSearchResults) {
		return
	}
	lineLen := utf8.RuneCountInString(e.textSearchResults[e.textSearchIdx].line)
	maxOff := max(0, lineLen-e.textSearchVisibleWidth())
	e.textSearchHOff = clamp(e.textSearchHOff+delta, 0, maxOff)
	e.textSearchHOffIdx = e.textSearchIdx
}

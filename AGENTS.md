# Agents

## Build & Verify

```sh
go build -o nn .
go vet ./...
gofmt -l .   # must print nothing
```

## Package Structure

All `.go` files are `package main` — no subdirectories, no tests.

## File Map

| File | Purpose |
|---|---|
| `main.go` | `Editor` struct, mode/focus, input line (`showInput`/`hideInput`/`confirm`), commands, sidebar navigation, cursor/scroll geometry, mouse, settings, init/layout, help text |
| `buffer.go` | `FileTab`, per-tab undo/redo, load/save (CRLF aware), editing ops, clipboard, indent/comment |
| `keys.go` | `handleGlobalKey` (overlays + shortcuts valid in every mode), `handleEditorKey`, `handleSidebarKey`, movement helpers |
| `search.go` | In-buffer search, project walking, fuzzy finder (Ctrl+P), text search across files (Ctrl+K) |
| `draw.go` | Drawing helpers (`drawText`, `drawBox`, `runeWidth`, `bufToDisp`/`dispToBuf`) and all screen drawing |
| `syntax.go` | Chroma highlighting — `langFromExt()`, `tokenTypeColor()`, debounced tokenizer |
| `theme.go` | 17 themes (Catppuccin, Tokyo Night, Dracula, etc.) |
| `git.go` | Pure-Go git via `go-git/v5` — async status, bounded Myers diff, line stats, diff/revert view, sidebar colors |

## Undo Rules

Undo history lives on each `FileTab` (`undoStack`, `redoStack`, `lastOp`). Call `saveUndoState` *before* modifying the buffer and only when something will actually change.

- `e.saveUndoState(opInsert)` — char insert
- `e.saveUndoState(opDeleteBk)` — backspace
- `e.saveUndoState(opDeleteFd)` — forward delete
- `e.saveUndoState(opNone)` — all bulk operations (indent, unindent, toggle comment, cut, paste, delete line, duplicate line, hunk revert)
- `e.breakUndoGroup()` ends the current group; navigation keys, clicks and whitespace after a word do this.
- The modified flag is derived from version numbers (`seq` vs `savedSeq`), so undoing back to the saved state clears it. Never set `e.modified = true` directly; call `e.setModified()` after every buffer change.

## Syntax Highlighting

- `langFromExt()` maps extensions → Chroma lexer name. No shebang detection — extensionless files get no highlighting.
- Chroma token types map to theme colors in `tokenTypeColor()`. The `Generic*` range is notably used for markdown formatting.
- `setModified()` marks tokens dirty and schedules `reparse()` (re-tokenize + git line stats) after `reparseDelay`; stale tokens are drawn until then. Set `syntaxTokens = nil` only to force a synchronous re-tokenize on the next draw (e.g. the file name changed).

## Background Work

`tview.Application.QueueUpdate`/`QueueUpdateDraw` **block until the callback has run**. Call them only from goroutines or timers, never from the UI goroutine. Git status, fuzzy file scanning and text search indexing run in goroutines and apply their results via `QueueUpdateDraw`.

## Selection

- `e.selection.Active` controls whether a selection exists. Use `selection.ordered()` / `e.selectionBounds()` instead of swapping endpoints by hand.
- When `End.X == 0 && End.Y > Start.Y`, the endpoint is at the start of the line *below* the last visually selected line. `e.selectedLineRange()` already excludes that line.

## Text Columns

Buffer columns (`Point.X`, search matches, fuzzy match indices) are **rune** indices, never byte offsets. Screen columns come from `bufToDisp()` (tabs and wide characters). Draw strings with `drawText()`, which advances by display width.

## tcell / tview Quirks

- **Ctrl+/** arrives as `tcell.KeyCtrlUnderscore` (ASCII 31, the same as Ctrl+_). Some terminals may send `KeyRune '/'` with Ctrl modifier — check both.
- **Shift+Tab** is `tcell.KeyBacktab`.
- tview stops the app on an unconsumed **Ctrl+C**; `handleGlobalKey` always consumes it.
- The mouse capture may receive a **nil event** (tview reuses the event returned by the previous capture call), and click/double-click actions are not generated once an event is consumed. `handleMouse` remembers the last position and works from `MouseLeftDown`.

## Active Buffer

`e.buffer` / `e.cursor` / `e.offset` / `e.selection` / `e.filename` / `e.modified` are the **active** tab's state. They're synced to `e.openFiles[e.activeTab]` via `saveCurrentTab()` / `restoreTab()`. Use `switchToTab()` / `openTab()` rather than calling those directly.

## Paths

`e.sidebarDir` and `FileTab.filepath` are always absolute; tabs are deduplicated by `filepath`. User-typed paths go through `resolvePath()` (relative to the sidebar directory); show paths with `displayPath()`.

## Settings

Theme, `hide_dotfiles`, and `sidebar_width` persist to `~/.config/nn/settings.json` via `loadSettings()` / `saveSettings()`.

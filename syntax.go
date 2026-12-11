package main

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/gdamore/tcell/v2"
)

// syntaxToken marks where a token starts; it colors runes up to the next one.
type syntaxToken struct {
	Type chroma.TokenType
	Line int
	Col  int
}

const (
	reparseDelay  = 150 * time.Millisecond
	maxHighlightB = 1024 * 1024
)

func langFromExt(name string) string {
	base := strings.ToLower(filepath.Base(name))
	switch base {
	case "makefile", "gnumakefile":
		return "makefile"
	case "dockerfile":
		return "dockerfile"
	}

	ext := filepath.Ext(name)
	if ext == "" {
		return ""
	}
	switch strings.ToLower(ext) {
	case ".go":
		return "go"
	case ".py":
		return "python"
	case ".js", ".mjs":
		return "javascript"
	case ".ts", ".tsx":
		return "typescript"
	case ".jsx":
		return "jsx"
	case ".rs":
		return "rust"
	case ".c":
		return "c"
	case ".h":
		return "c"
	case ".cpp", ".cc", ".cxx", ".hpp":
		return "cpp"
	case ".java":
		return "java"
	case ".rb":
		return "ruby"
	case ".sh", ".bash", ".env", ".envrc":
		return "bash"
	case ".zsh", ".zshrc", ".zprofile", ".zshenv", ".zlogin", ".zlogout":
		return "bash"
	case ".bashrc", ".bash_profile", ".bash_logout", ".bash_aliases", ".bash_completion", ".profile":
		return "bash"
	case ".yaml", ".yml":
		return "yaml"
	case ".json", ".prettierrc", ".eslintrc", ".babelrc":
		return "json"
	case ".toml":
		return "toml"
	case ".md", ".markdown":
		return "markdown"
	case ".html", ".htm":
		return "html"
	case ".css":
		return "css"
	case ".sql":
		return "sql"
	case ".php", ".phtml", ".php3", ".php4", ".php5", ".php7", ".phps":
		return "php"
	case ".xml", ".xsd", ".xsl", ".xslt", ".svg", ".plist":
		return "xml"
	case ".lua":
		return "lua"
	case ".zig":
		return "zig"
	case ".swift":
		return "swift"
	case ".kt", ".kts":
		return "kotlin"
	case ".scala":
		return "scala"
	case ".ex", ".exs":
		return "elixir"
	case ".r":
		return "r"
	case ".svelte":
		return "svelte"
	case ".vue":
		return "vue"
	case ".proto":
		return "protobuf"
	case ".tf", ".tfvars":
		return "terraform"
	case ".dockerfile":
		return "dockerfile"
	case ".editorconfig", ".gitmodules":
		return "ini"
	case ".gitignore", ".dockerignore", ".gitattributes":
		return "gitignore"
	case ".nix":
		return "nix"
	case ".fish":
		return "fish"
	case ".ml", ".mli":
		return "ocaml"
	case ".mk", ".mak":
		return "makefile"
	default:
		return ""
	}
}

func tokenTypeColor(tt chroma.TokenType) tcell.Color {
	if tt >= chroma.Comment && tt < chroma.Generic {
		return colComment
	}
	if tt == chroma.Keyword || tt == chroma.KeywordDeclaration || tt == chroma.KeywordNamespace ||
		tt == chroma.KeywordReserved || tt == chroma.KeywordPseudo || tt == chroma.KeywordConstant ||
		tt == chroma.OperatorWord {
		return colKeyword
	}
	if tt == chroma.KeywordType || tt == chroma.NameClass || tt == chroma.NameDecorator ||
		tt == chroma.NameException {
		return colType
	}
	if tt == chroma.NameFunction || tt == chroma.NameFunctionMagic || tt == chroma.NameProperty {
		return colFunction
	}
	if tt == chroma.NameBuiltin || tt == chroma.NameBuiltinPseudo {
		return colKeyword
	}
	if tt == chroma.NameConstant || tt == chroma.NameVariableGlobal ||
		tt == chroma.NameVariable || tt == chroma.NameNamespace {
		return colType
	}
	if tt >= chroma.LiteralString && tt < chroma.LiteralNumber {
		return colString
	}
	if tt >= chroma.LiteralNumber && tt < chroma.Operator {
		return colNumber
	}
	if tt == chroma.Operator || tt == chroma.Punctuation || tt == chroma.GenericEmph ||
		tt == chroma.GenericStrong || tt == chroma.GenericDeleted || tt == chroma.GenericInserted {
		return colOperator
	}
	if tt == chroma.NameTag {
		return colKeyword
	}
	if tt == chroma.NameAttribute || tt == chroma.NameEntity || tt == chroma.NameLabel ||
		tt == chroma.NameOther || tt == chroma.NameDecorator {
		return colBlue
	}
	return colText
}

// scheduleReparse re-tokenizes the active buffer and recomputes git line
// stats once typing pauses. Until then the previous tokens are used.
func (e *Editor) scheduleReparse() {
	if e.reparseTimer != nil {
		e.reparseTimer.Stop()
	}
	e.reparseTimer = time.AfterFunc(reparseDelay, func() {
		e.app.QueueUpdateDraw(e.reparse)
	})
}

func (e *Editor) reparse() {
	if e.activeFile().tokensDirty {
		e.tokenizeBuffer()
	}
	e.updateGitLineStat()
}

func (e *Editor) tokenizeBuffer() {
	tab := e.activeFile()
	tab.tokensDirty = false
	tab.syntaxTokens = tokenize(tab.filename, e.buffer)
}

// tokenize returns the syntax tokens for buf, or an empty (non-nil) slice if
// the file type is unknown or the file is too large to highlight.
func tokenize(filename string, buf []string) []syntaxToken {
	none := []syntaxToken{}
	lang := langFromExt(filename)
	if lang == "" {
		return none
	}
	lexer := lexers.Get(lang)
	if lexer == nil {
		return none
	}
	size := 0
	for _, l := range buf {
		size += len(l) + 1
	}
	if size > maxHighlightB {
		return none
	}
	iterator, err := lexer.Tokenise(nil, strings.Join(buf, "\n"))
	if err != nil {
		return none
	}

	tokens := none
	line, col := 0, 0
	for _, t := range iterator.Tokens() {
		if t.Type == chroma.EOFType {
			continue
		}
		record := !(t.Type == chroma.Text && strings.TrimSpace(t.Value) == "")
		first := true
		for _, ch := range t.Value {
			if ch == '\n' {
				line++
				col = 0
				first = true
				continue
			}
			if first && record {
				tokens = append(tokens, syntaxToken{Type: t.Type, Line: line, Col: col})
				first = false
			}
			col++
		}
	}
	return tokens
}

// tokenColorAt returns the color for the rune at (line, col).
func (e *Editor) tokenColorAt(tab *FileTab, line, col int) tcell.Color {
	toks := tab.syntaxTokens
	lo, hi := 0, len(toks)-1
	var result *syntaxToken
	for lo <= hi {
		mid := lo + (hi-lo)/2
		t := &toks[mid]
		if t.Line < line || (t.Line == line && t.Col <= col) {
			result = t
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if result != nil && result.Line == line {
		return tokenTypeColor(result.Type)
	}
	return colText
}

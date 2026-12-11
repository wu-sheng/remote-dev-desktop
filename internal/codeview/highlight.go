package codeview

import (
	"strings"
	"unicode/utf8"
)

// Syntax highlighting runs here, not in the page: a small lexer per file type marks ranges of
// the text, and the page colors those ranges of the text it shows as plain text. Nothing in
// a file is ever parsed as markup.

type kind uint8

const (
	kComment kind = iota + 1
	kString
	kKeyword
	kType
	kNumber
	kConst
	kFunc
	kMeta
	kVar
	kProp
	kTag
	kAttr
	kHeading
	kAdded
	kRemoved
)

// kindClass is each kind's style class in the page (indexed by kind).
var kindClass = []string{"", "c", "s", "k", "t", "n", "b", "f", "m", "v", "p", "g", "a", "h", "i", "d"}

type span struct {
	start, end int // byte offsets
	k          kind
}

type spans []span

func (s *spans) add(start, end int, k kind) {
	if end > start && k != 0 {
		*s = append(*s, span{start, end, k})
	}
}

// maxTokens bounds a highlight's size; past it the rest of the file has no colors.
const maxTokens = 60000

// highlight colors text as lang: flat [start, length, kind, …] triples in UTF-16 code units
// (what the page's strings count), in order and without overlaps.
func highlight(lang, text string) []int {
	lx := lexers[lang]
	if lx == nil {
		return nil
	}
	var sp spans
	lx(text, &sp)
	return utf16Spans(text, sp)
}

// utf16Spans converts byte spans to UTF-16 offsets. An invalid byte counts as one unit: JSON
// carries it as U+FFFD.
func utf16Spans(text string, sp spans) []int {
	out := make([]int, 0, 3*min(len(sp), maxTokens))
	pos, u := 0, 0
	adv := func(to int) {
		for pos < to {
			c := text[pos]
			if c < utf8.RuneSelf {
				pos++
				u++
				continue
			}
			r, size := utf8.DecodeRuneInString(text[pos:])
			if r >= 0x10000 {
				u += 2
			} else {
				u++
			}
			pos += size
		}
	}
	for _, s := range sp {
		if s.start < pos || s.end > len(text) {
			continue // overlaps the one before: lexers emit in order, so this is a bug guard
		}
		if len(out) >= 3*maxTokens {
			break
		}
		adv(s.start)
		start := u
		adv(s.end)
		out = append(out, start, u-start, int(s.k))
	}
	return out
}

// ---- the generic lexer: C-like, scripting and configuration languages -------------------

type quote struct {
	open, close string
	escape      bool // a backslash escapes the next character
	multiline   bool // may run over lines
	char        bool // a character literal: closes within a few bytes, else is no string at all (Rust lifetimes)
}

type words map[string]bool

func wordSet(s string) words {
	w := words{}
	for _, f := range strings.Fields(s) {
		w[f] = true
	}
	return w
}

type langDef struct {
	line       []string    // line comment openers
	block      [][2]string // block comment delimiters
	lineStart  []string    // comment openers that count only at the start of a line
	quotes     []quote     // string delimiters, the longest first
	keywords   words
	types      words
	consts     words
	fold       bool   // keywords are case-insensitive (stored in lower case)
	identExtra string // characters allowed in identifiers besides letters, digits and '_'
	hashWord   bool   // a '#' line comment counts only at the start of a word (shell)
	vars       bool   // $name, ${…} and $(…) are variables
	at         bool   // @name is an annotation or decorator
	preproc    bool   // a line starting with '#' is a preprocessor directive
	calls      bool   // an identifier followed by '(' is a function
	strPrefix  string // letters that may prefix a string literal (r"…", b'…', f"…")
	keyColon   bool   // a string or word followed by ':' is a key (JSON)
	keyEquals  bool   // the first word of a line, followed by '=', is a key (TOML, INI)
	sections   bool   // a line "[name]" is a section heading
	firstWord  bool   // keywords count only as the first word of a line (Dockerfile)
	targets    bool   // "name:" at the start of a line is a target (Makefile)
}

func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }
func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == '\v'
}

func (d *langDef) identStart(c byte) bool {
	return isLetter(c) || c == '_' || c >= utf8.RuneSelf || (strings.IndexByte(d.identExtra, c) >= 0 && !isDigit(c))
}

func (d *langDef) identEnd(s string, i int) int {
	for i < len(s) {
		c := s[i]
		if isLetter(c) || isDigit(c) || c == '_' || c >= utf8.RuneSelf || strings.IndexByte(d.identExtra, c) >= 0 {
			i++
			continue
		}
		break
	}
	return i
}

func lineEnd(s string, i int) int {
	if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
		return i + j
	}
	return len(s)
}

// next returns the first byte after i that is not a space or tab, or 0.
func next(s string, i int) byte {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i < len(s) {
		return s[i]
	}
	return 0
}

func runeLen(s string, i int) int {
	if s[i] < utf8.RuneSelf {
		return 1
	}
	_, n := utf8.DecodeRuneInString(s[i:])
	return n
}

// scan returns where the string opened at i ends; ok is false when it is no string.
func (q quote) scan(s string, i int) (int, bool) {
	j := i + len(q.open)
	for j < len(s) {
		if q.char && j-i > 14 {
			return 0, false
		}
		c := s[j]
		if q.escape && c == '\\' {
			j += 2
			continue
		}
		if strings.HasPrefix(s[j:], q.close) {
			return j + len(q.close), true
		}
		if c == '\n' && !q.multiline {
			return j, !q.char // an unclosed string ends with its line
		}
		j++
	}
	if q.char {
		return 0, false
	}
	return len(s), true
}

func (d *langDef) quoteAt(s string, i int) (quote, bool) {
	for _, q := range d.quotes {
		if strings.HasPrefix(s[i:], q.open) {
			return q, true
		}
	}
	return quote{}, false
}

// comment returns the end of a comment starting at i, if one does.
func (d *langDef) comment(s string, i int, atLine bool) (int, bool) {
	for _, b := range d.block {
		if strings.HasPrefix(s[i:], b[0]) {
			if k := strings.Index(s[i+len(b[0]):], b[1]); k >= 0 {
				return i + len(b[0]) + k + len(b[1]), true
			}
			return len(s), true
		}
	}
	for _, l := range d.line {
		if strings.HasPrefix(s[i:], l) {
			if d.hashWord && l == "#" && i > 0 && !isSpace(s[i-1]) && s[i-1] != ';' {
				continue
			}
			return lineEnd(s, i), true
		}
	}
	if atLine {
		for _, l := range d.lineStart {
			if strings.HasPrefix(s[i:], l) {
				return lineEnd(s, i), true
			}
		}
	}
	return 0, false
}

func (d *langDef) classify(w string) kind {
	if d.fold {
		w = strings.ToLower(w)
	}
	switch {
	case d.keywords[w]:
		return kKeyword
	case d.types[w]:
		return kType
	case d.consts[w]:
		return kConst
	}
	return 0
}

// varEnd returns the end of a $variable at i ($name, ${…}, $(…), $1, $?), or i.
func varEnd(s string, i int) int {
	if i+1 >= len(s) {
		return i
	}
	switch c := s[i+1]; {
	case c == '{' || c == '(':
		closer, depth := byte('}'), 0
		if c == '(' {
			closer = ')'
		}
		for j := i + 1; j < len(s) && s[j] != '\n'; j++ {
			switch s[j] {
			case c:
				depth++
			case closer:
				if depth--; depth == 0 {
					return j + 1
				}
			}
		}
		return i
	case isLetter(c) || c == '_':
		j := i + 1
		for j < len(s) && (isLetter(s[j]) || isDigit(s[j]) || s[j] == '_') {
			j++
		}
		return j
	case isDigit(c) || strings.IndexByte("?#@*!$-", c) >= 0:
		return i + 2
	}
	return i
}

func numberEnd(s string, i int) int {
	j := i
	for j < len(s) {
		c := s[j]
		switch {
		case isLetter(c) || isDigit(c) || c == '_':
			j++
		case c == '.' && j+1 < len(s) && isDigit(s[j+1]):
			j++
		case (c == '+' || c == '-') && j > i && (s[j-1]|0x20 == 'e' || s[j-1]|0x20 == 'p') &&
			!(len(s[i:j]) > 1 && s[i+1]|0x20 == 'x' && s[j-1]|0x20 == 'e'):
			j++
		default:
			return j
		}
	}
	return j
}

func (d *langDef) lex(s string, out *spans) {
	i, atLine := 0, true // atLine: only blanks since the line began
	for i < len(s) {
		c := s[i]
		if c == '\n' {
			i, atLine = i+1, true
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\f' {
			i++
			continue
		}
		first := atLine
		atLine = false
		if first && d.preproc && c == '#' {
			j := lineEnd(s, i)
			out.add(i, j, kMeta)
			i = j
			continue
		}
		if first && d.sections && c == '[' {
			if j := lineEnd(s, i); strings.Contains(s[i:j], "]") {
				end := i + strings.LastIndexByte(s[i:j], ']') + 1
				out.add(i, end, kHeading)
				i = end
				continue
			}
		}
		if j, ok := d.comment(s, i, first); ok {
			out.add(i, j, kComment)
			i = j
			continue
		}
		if q, ok := d.quoteAt(s, i); ok {
			if j, ok := q.scan(s, i); ok {
				k := kString
				if d.keyColon && next(s, j) == ':' {
					k = kProp
				}
				out.add(i, j, k)
				i = j
				continue
			}
		}
		if d.vars && c == '$' {
			if j := varEnd(s, i); j > i {
				out.add(i, j, kVar)
				i = j
				continue
			}
		}
		if d.at && c == '@' && i+1 < len(s) && d.identStart(s[i+1]) {
			j := d.identEnd(s, i+1)
			out.add(i, j, kMeta)
			i = j
			continue
		}
		if isDigit(c) || (c == '.' && i+1 < len(s) && isDigit(s[i+1]) && (i == 0 || !d.identStart(s[i-1]))) {
			j := numberEnd(s, i)
			out.add(i, j, kNumber)
			i = j
			continue
		}
		if d.identStart(c) {
			j := d.identEnd(s, i)
			w := s[i:j]
			if d.strPrefix != "" && j < len(s) && (s[j] == '"' || s[j] == '\'') && len(w) <= 3 && allIn(strings.ToLower(w), d.strPrefix) {
				if q, ok := d.quoteAt(s, j); ok {
					if e, ok := q.scan(s, j); ok {
						out.add(i, e, kString)
						i = e
						continue
					}
				}
			}
			k := d.classify(w)
			switch {
			case d.firstWord && k == kKeyword && !first:
				k = 0
			case k != 0:
			case d.targets && first && next(s, j) == ':' && !strings.HasPrefix(s[skipBlank(s, j):], ":="):
				k = kFunc
			case d.keyEquals && first && (next(s, j) == '=' || next(s, j) == ':'):
				k = kProp
			case d.keyColon && next(s, j) == ':':
				k = kProp
			case d.calls && next(s, j) == '(':
				k = kFunc
			}
			out.add(i, j, k)
			i = j
			continue
		}
		i += runeLen(s, i)
	}
}

func skipBlank(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

func allIn(w, set string) bool {
	for i := 0; i < len(w); i++ {
		if strings.IndexByte(set, w[i]) < 0 {
			return false
		}
	}
	return true
}

// ---- line-oriented and markup formats -------------------------------------------------

// eachLine calls fn with the bounds of every line, the newline excluded.
func eachLine(s string, fn func(start, end int)) {
	for i := 0; i <= len(s); {
		j := lineEnd(s, i)
		fn(i, j)
		if j == len(s) {
			return
		}
		i = j + 1
	}
}

func lexDiff(s string, out *spans) {
	eachLine(s, func(a, b int) {
		l := s[a:b]
		switch {
		case strings.HasPrefix(l, "+++ "), strings.HasPrefix(l, "--- "), strings.HasPrefix(l, "diff "),
			strings.HasPrefix(l, "index "), strings.HasPrefix(l, "new file"), strings.HasPrefix(l, "deleted file"):
			out.add(a, b, kMeta)
		case strings.HasPrefix(l, "@@"):
			out.add(a, b, kKeyword)
		case strings.HasPrefix(l, "+"):
			out.add(a, b, kAdded)
		case strings.HasPrefix(l, "-"):
			out.add(a, b, kRemoved)
		}
	})
}

func lexMarkdown(s string, out *spans) {
	fence, fenceAt := "", 0
	eachLine(s, func(a, b int) {
		l := s[a:b]
		t := strings.TrimLeft(l, " \t")
		ind := a + len(l) - len(t)
		if fence != "" {
			if strings.HasPrefix(t, fence) {
				out.add(fenceAt, b, kString)
				fence = ""
			}
			return
		}
		switch {
		case strings.HasPrefix(t, "```"), strings.HasPrefix(t, "~~~"):
			fence, fenceAt = t[:3], a
			return
		case strings.HasPrefix(t, "#"):
			n := len(t) - len(strings.TrimLeft(t, "#"))
			if n <= 6 && (len(t) == n || t[n] == ' ' || t[n] == '\t') {
				out.add(a, b, kHeading)
				return
			}
		case strings.HasPrefix(t, ">"):
			out.add(a, b, kComment)
			return
		case strings.HasPrefix(t, "- "), strings.HasPrefix(t, "* "), strings.HasPrefix(t, "+ "):
			out.add(ind, ind+1, kMeta)
		}
		// inline code, then link targets
		for i := a; i < b; i++ {
			switch s[i] {
			case '`':
				if j := strings.IndexByte(s[i+1:b], '`'); j >= 0 {
					out.add(i, i+j+2, kString)
					i += j + 1
				}
			case ']':
				if i+1 < b && s[i+1] == '(' {
					if j := strings.IndexByte(s[i+2:b], ')'); j >= 0 {
						out.add(i+2, i+2+j, kAttr)
						i += j + 2
					}
				}
			case '<':
				if strings.HasPrefix(s[i:b], "<!--") {
					j := strings.Index(s[i:b], "-->")
					if j < 0 {
						out.add(i, b, kComment)
						i = b
					} else {
						out.add(i, i+j+3, kComment)
						i += j + 2
					}
				}
			}
		}
	})
	if fence != "" {
		out.add(fenceAt, len(s), kString)
	}
}

func isTagChar(c byte) bool {
	return isLetter(c) || isDigit(c) || c == '-' || c == '_' || c == ':' || c == '.' || c >= utf8.RuneSelf
}

func lexMarkup(s string, out *spans) {
	until := func(i int, end string) int {
		if j := strings.Index(s[i:], end); j >= 0 {
			return i + j + len(end)
		}
		return len(s)
	}
	for i := 0; i < len(s); {
		switch {
		case strings.HasPrefix(s[i:], "<!--"):
			j := until(i+4, "-->")
			out.add(i, j, kComment)
			i = j
		case strings.HasPrefix(s[i:], "<![CDATA["):
			j := until(i+9, "]]>")
			out.add(i, j, kString)
			i = j
		case strings.HasPrefix(s[i:], "<!"), strings.HasPrefix(s[i:], "<?"):
			j := until(i+2, ">")
			out.add(i, j, kMeta)
			i = j
		case s[i] == '<' && i+1 < len(s) && (isLetter(s[i+1]) || s[i+1] == '/'):
			j := i + 1
			if s[j] == '/' {
				j++
			}
			for j < len(s) && isTagChar(s[j]) {
				j++
			}
			out.add(i, j, kTag)
			i = j
			for i < len(s) && s[i] != '>' && s[i] != '<' {
				c := s[i]
				switch {
				case c == '"' || c == '\'':
					e := strings.IndexByte(s[i+1:], c)
					end := len(s)
					if e >= 0 {
						end = i + 1 + e + 1
					}
					out.add(i, end, kString)
					i = end
				case c == '/' && i+1 < len(s) && s[i+1] == '>':
					out.add(i, i+1, kTag)
					i++
				case isLetter(c) || c == '_' || c == ':' || c == '@':
					j := i + 1
					for j < len(s) && (isTagChar(s[j]) || s[j] == '@') {
						j++
					}
					out.add(i, j, kAttr)
					i = j
				default:
					i += runeLen(s, i)
				}
			}
			if i < len(s) && s[i] == '>' {
				out.add(i, i+1, kTag)
				i++
			}
		case s[i] == '&':
			j := i + 1
			for j < len(s) && j-i < 12 && (isLetter(s[j]) || isDigit(s[j]) || s[j] == '#') {
				j++
			}
			if j < len(s) && s[j] == ';' && j > i+1 {
				out.add(i, j+1, kConst)
				i = j + 1
			} else {
				i++
			}
		default:
			i += runeLen(s, i)
		}
	}
}

// lexCSS colors CSS, SCSS and Less: selectors outside braces, properties and values inside.
func lexCSS(lineComments bool) func(string, *spans) {
	d := &langDef{identExtra: "-"}
	return func(s string, out *spans) {
		depth := 0
		for i := 0; i < len(s); {
			c := s[i]
			switch {
			case strings.HasPrefix(s[i:], "/*"):
				j := len(s)
				if k := strings.Index(s[i+2:], "*/"); k >= 0 {
					j = i + 2 + k + 2
				}
				out.add(i, j, kComment)
				i = j
			case lineComments && strings.HasPrefix(s[i:], "//"):
				j := lineEnd(s, i)
				out.add(i, j, kComment)
				i = j
			case c == '"' || c == '\'':
				j, _ := quote{open: string(c), close: string(c), escape: true}.scan(s, i)
				out.add(i, j, kString)
				i = j
			case c == '{':
				depth++
				i++
			case c == '}':
				depth = max(0, depth-1)
				i++
			case c == '@' && i+1 < len(s) && d.identStart(s[i+1]):
				j := d.identEnd(s, i+1)
				out.add(i, j, kKeyword)
				i = j
			case c == '!' && strings.HasPrefix(s[i:], "!important"):
				out.add(i, i+10, kKeyword)
				i += 10
			case c == '#' && depth > 0:
				j := d.identEnd(s, i+1)
				out.add(i, j, kNumber)
				i = max(j, i+1)
			case (c == '#' || c == '.') && depth == 0 && i+1 < len(s) && d.identStart(s[i+1]):
				j := d.identEnd(s, i+1)
				out.add(i, j, kAttr)
				i = j
			case c == ':' && depth == 0 && i+1 < len(s) && (s[i+1] == ':' || d.identStart(s[i+1])):
				j := i + 1
				if s[j] == ':' {
					j++
				}
				j = d.identEnd(s, j)
				out.add(i, j, kMeta)
				i = j
			case isDigit(c) || (c == '.' && i+1 < len(s) && isDigit(s[i+1])) ||
				(c == '-' && i+1 < len(s) && (isDigit(s[i+1]) || s[i+1] == '.') && depth > 0):
				j := i + 1
				for j < len(s) && (isDigit(s[j]) || s[j] == '.' || isLetter(s[j]) || s[j] == '%') {
					j++
				}
				out.add(i, j, kNumber)
				i = j
			case d.identStart(c):
				j := d.identEnd(s, i)
				switch {
				case depth == 0:
					out.add(i, j, kTag)
				case next(s, j) == '(':
					out.add(i, j, kFunc)
				case next(s, j) == ':' && depth > 0:
					out.add(i, j, kProp)
				}
				i = j
			default:
				i += runeLen(s, i)
			}
		}
	}
}

var yamlConsts = wordSet("true false yes no on off null ~ True False Yes No On Off Null TRUE FALSE NULL")

// lexYAML colors YAML line by line: keys, comments, quoted strings, anchors and plain scalars
// that are numbers or constants.
func lexYAML(s string, out *spans) {
	eachLine(s, func(a, b int) {
		i := skipBlank(s, a)
		if strings.HasPrefix(s[i:b], "---") || strings.HasPrefix(s[i:b], "...") {
			if i == a {
				out.add(a, b, kMeta)
				return
			}
		}
		for i < b && s[i] == '-' && (i+1 == b || s[i+1] == ' ') {
			i = skipBlank(s, i+1)
		}
		// key
		if k := yamlKeyEnd(s, i, b); k > i {
			out.add(i, k, kProp)
			i = k + 1
		}
		for i < b {
			c := s[i]
			switch {
			case c == '#' && (i == a || isSpace(s[i-1])):
				out.add(i, b, kComment)
				return
			case c == '"' || c == '\'':
				j, _ := quote{open: string(c), close: string(c), escape: c == '"'}.scan(s, i)
				out.add(i, j, kString)
				i = j
			case (c == '&' || c == '*') && i+1 < b && !isSpace(s[i+1]):
				j := i + 1
				for j < b && !isSpace(s[j]) && s[j] != ',' && s[j] != ']' && s[j] != '}' {
					j++
				}
				out.add(i, j, kVar)
				i = j
			case c == '!' && (i == a || isSpace(s[i-1])):
				j := i + 1
				for j < b && !isSpace(s[j]) {
					j++
				}
				out.add(i, j, kMeta)
				i = j
			case isSpace(c) || c == ',' || c == '[' || c == ']' || c == '{' || c == '}' || c == '|' || c == '>':
				i++
			default:
				j := i
				for j < b && s[j] != ',' && s[j] != ']' && s[j] != '}' && !(s[j] == '#' && isSpace(s[j-1])) {
					j++
				}
				v := strings.TrimRight(s[i:j], " \t\r")
				switch {
				case yamlConsts[v]:
					out.add(i, i+len(v), kConst)
				case v != "" && (isDigit(v[0]) || (len(v) > 1 && (v[0] == '-' || v[0] == '.') && isDigit(v[1]))) && isNumberish(v):
					out.add(i, i+len(v), kNumber)
				}
				i = j
			}
		}
	})
}

func isNumberish(v string) bool {
	for i := 0; i < len(v); i++ {
		c := v[i]
		if !(isDigit(c) || c == '.' || c == '_' || c == '-' || c == '+' || c == 'e' || c == 'E' || c == 'x' || c == 'o' || c == ':' || (c|0x20 >= 'a' && c|0x20 <= 'f')) {
			return false
		}
	}
	return true
}

// yamlKeyEnd returns the position of the ':' ending a mapping key that starts at i, or i.
func yamlKeyEnd(s string, i, b int) int {
	if i >= b {
		return i
	}
	j := i
	if c := s[i]; c == '"' || c == '\'' {
		e, ok := quote{open: string(c), close: string(c), escape: c == '"'}.scan(s, i)
		if !ok || e >= b || s[e] != ':' {
			return i
		}
		return e
	}
	if c := s[i]; c == '#' || c == '[' || c == '{' || c == '&' || c == '*' || c == '!' || c == '|' || c == '>' || c == '%' || c == '@' || c == '`' {
		return i
	}
	for j < b {
		if s[j] == ':' && (j+1 == b || s[j+1] == ' ' || s[j+1] == '\t') {
			return j
		}
		if s[j] == '#' && j > i && isSpace(s[j-1]) {
			return i
		}
		j++
	}
	return i
}

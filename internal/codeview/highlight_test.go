package codeview

import (
	"strings"
	"testing"
	"unicode/utf16"
)

// classOf returns the style class of the token that exactly covers the first occurrence of
// word in text, "" when no token does.
func classOf(t *testing.T, lang, text, word string) string {
	t.Helper()
	i := strings.Index(text, word)
	if i < 0 {
		t.Fatalf("%q not in text", word)
	}
	var sp spans
	lexers[lang](text, &sp)
	for _, s := range sp {
		if s.start == i && s.end == i+len(word) {
			return kindClass[s.k]
		}
	}
	return ""
}

func TestHighlightLanguages(t *testing.T) {
	cases := []struct {
		lang, text string
		want       map[string]string // token → class
	}{
		{"go", "package main\n\n// a comment with \"quotes\"\nfunc start() {\n\ts := \"http://x // not a comment\"\n\tr := 'x'\n\tvar n int = 0x1F + 1.5e-3\n\treturn nil\n}\n`raw\nstring`\n",
			map[string]string{"package": "k", "// a comment with \"quotes\"": "c", "func": "k", "start": "f",
				`"http://x // not a comment"`: "s", "'x'": "s", "int": "t", "0x1F": "n", "1.5e-3": "n", "nil": "b", "`raw\nstring`": "s"}},
		{"python", "@decorator\ndef f(x):\n    '''doc\n    string'''\n    return r'\\d' if x is None else f\"{x}\"  # note\n",
			map[string]string{"@decorator": "m", "def": "k", "'''doc\n    string'''": "s", `r'\d'`: "s", "None": "b", `f"{x}"`: "s", "# note": "c"}},
		{"js", "const a = `t ${b}`; /* block\n */ let x = obj.call(1)\n",
			map[string]string{"const": "k", "`t ${b}`": "s", "/* block\n */": "c", "call": "f", "1": "n"}},
		{"rust", "fn f<'a>(x: &'a str) -> char { 'z' }\n",
			map[string]string{"fn": "k", "str": "t", "'z'": "s"}},
		{"c", "#include <stdio.h>\nint main(void) { return 0; }\n",
			map[string]string{"#include <stdio.h>": "m", "int": "t", "return": "k"}},
		{"shell", "#!/bin/sh\nif [ -n \"$HOME\" ]; then echo ${X:-y} a#b; fi # done\n",
			map[string]string{"#!/bin/sh": "c", "if": "k", `"$HOME"`: "s", "${X:-y}": "v", "fi": "k", "# done": "c"}},
		{"json", "{\"key\": \"value\", \"n\": 12, \"ok\": true, \"z\": null}\n",
			map[string]string{`"key"`: "p", `"value"`: "s", "12": "n", "true": "b", "null": "b"}},
		{"yaml", "# config\nname: \"demo\"\nreplicas: 3\nenabled: true\nlist:\n  - &anchor item\nurl: http://x#y\n",
			map[string]string{"# config": "c", "name": "p", `"demo"`: "s", "3": "n", "true": "b", "&anchor": "v", "url": "p"}},
		{"toml", "[server]\nport = 8080 # comment\nname = \"x\"\n",
			map[string]string{"[server]": "h", "port": "p", "8080": "n", "# comment": "c", `"x"`: "s"}},
		{"markup", "<!-- c --><a href=\"x\" data-v='y'>&amp; text</a>",
			map[string]string{"<!-- c -->": "c", "<a": "g", "href": "a", `"x"`: "s", "&amp;": "b", "</a": "g"}},
		{"markdown", "# Title\n\nSome `code` and [link](http://x).\n\n```go\nfunc x() {}\n```\n",
			map[string]string{"# Title": "h", "`code`": "s", "http://x": "a", "```go\nfunc x() {}\n```": "s"}},
		{"css", "/* c */\n.btn:hover, #main { color: #fff; margin: -2px 1.5em; }\n@media (max-width:900px) {}\n",
			map[string]string{"/* c */": "c", ".btn": "a", ":hover": "m", "#main": "a", "color": "p", "#fff": "n", "-2px": "n", "@media": "k"}},
		{"diff", "--- a/x\n+++ b/x\n@@ -1 +1 @@\n-old\n+new\n",
			map[string]string{"--- a/x": "m", "@@ -1 +1 @@": "k", "-old": "d", "+new": "i"}},
		{"make", "BIN := bin/x\nall: lint test\n\t$(GO) build -o $(BIN)\n.PHONY: all\n",
			map[string]string{"all": "f", "$(GO)": "v", ".PHONY": "f"}},
		{"docker", "FROM golang:1.24 AS build\nRUN go build # x\n",
			map[string]string{"FROM": "k", "RUN": "k"}},
		{"sql", "SELECT id FROM t WHERE name = 'it''s' -- c\n",
			map[string]string{"SELECT": "k", "FROM": "k", "-- c": "c"}},
	}
	for _, c := range cases {
		for word, want := range c.want {
			if got := classOf(t, c.lang, c.text, word); got != want {
				t.Errorf("%s: %q is %q, want %q", c.lang, word, got, want)
			}
		}
	}
}

func TestHighlightRanges(t *testing.T) {
	// Offsets count UTF-16 units: an emoji is two, an invalid byte (sent as U+FFFD) one.
	text := "a := \"😀é\" // ok\n\xff\nx := 1\n"
	toks := highlight("go", text)
	if len(toks)%3 != 0 {
		t.Fatalf("tokens = %v", toks)
	}
	units := utf16.Encode([]rune(strings.ToValidUTF8(text, "\uFFFD")))
	got := map[string]string{}
	last := 0
	for i := 0; i < len(toks); i += 3 {
		start, n, k := toks[i], toks[i+1], toks[i+2]
		if start < last || n <= 0 || start+n > len(units) {
			t.Fatalf("token %v out of order or range", toks[i:i+3])
		}
		last = start + n
		got[string(utf16.Decode(units[start:start+n]))] = kindClass[k]
	}
	for word, want := range map[string]string{`"😀é"`: "s", "// ok": "c", "1": "n"} {
		if got[word] != want {
			t.Errorf("%q = %q, want %q (all: %v)", word, got[word], want, got)
		}
	}
}

func TestDetectLang(t *testing.T) {
	for name, want := range map[string]string{
		"main.go": "go", "Makefile": "make", "Dockerfile.dev": "docker", "x.tsx": "ts", "README.md": "markdown",
		"desktop-server.service": "ini", "haproxy.cfg": "conf", "go.mod": "gomod", "LICENSE": "", "data.bin": "",
		".gitignore": "ignore", "ci.yml": "yaml", "page.HTML": "markup",
	} {
		if got := detectLang(name, ""); got != want {
			t.Errorf("detectLang(%q) = %q, want %q", name, got, want)
		}
	}
	for head, want := range map[string]string{
		"#!/usr/bin/env python3\n": "python", "#!/bin/bash -e\n": "shell", "#!/usr/bin/env -S node --x\n": "js", "plain\n": "",
	} {
		if got := detectLang("script", head); got != want {
			t.Errorf("shebang %q = %q, want %q", head, got, want)
		}
	}
	for id := range lexers {
		if langNames[id] == "" {
			t.Errorf("%s has no display name", id)
		}
	}
}

// Lexers must terminate and stay in bounds on any input, unclosed constructs included.
func TestHighlightOddInput(t *testing.T) {
	inputs := []string{"", "\"", "'", "/*", "<!--", "<a href=\"", "```", "$(", "${", "@", "#", "\\", "0x", "1e+", ".", "a\r\nb",
		"\xff\xfe", strings.Repeat("(", 1000), "'''", "r'", "[[", "--[[", "<?", "&#", "- &", "key: 'x", "a:\n  - b: c"}
	for id := range lexers {
		for _, in := range inputs {
			toks := highlight(id, in)
			if len(toks)%3 != 0 {
				t.Errorf("%s %q: %v", id, in, toks)
			}
		}
	}
}

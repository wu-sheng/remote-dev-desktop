package codeview

import (
	"testing"
)

func TestParseUnifiedDiff(t *testing.T) {
	// One line changed in the middle of a file: a single narrow hunk.
	out := "diff --git a/a b/b\n" +
		"index 111..222 100644\n" +
		"--- a/a\n+++ b/b\n" +
		"@@ -1,3 +1,3 @@\n a\n-b\n+B\n c\n"
	r := parseUnifiedDiff([]byte(out))
	if len(r.Hunks) != 1 || r.Added != 1 || r.Removed != 1 {
		t.Fatalf("parse = %+v", r)
	}
	ops := ""
	for _, l := range r.Hunks[0].Lines {
		ops += l.Op
	}
	if ops != " -+ " {
		t.Errorf("ops = %q, want %q", ops, " -+ ")
	}
	h := r.Hunks[0]
	if h.OldStart != 1 || h.NewStart != 1 {
		t.Errorf("hunk header = %+v", h)
	}
	// Line numbers: the context 'a' is old 1/new 1; the '-b' is old 2; the '+B' is new 2.
	if h.Lines[0].Old != 1 || h.Lines[0].New != 1 || h.Lines[1].Old != 2 || h.Lines[2].New != 2 {
		t.Errorf("line numbers = %+v", h.Lines)
	}
}

func TestParseUnifiedDiffNoNewline(t *testing.T) {
	out := "@@ -1 +1 @@\n-old\n\\ No newline at end of file\n+new\n\\ No newline at end of file\n"
	r := parseUnifiedDiff([]byte(out))
	if len(r.Hunks) != 1 {
		t.Fatalf("hunks = %+v", r)
	}
	ls := r.Hunks[0].Lines
	if len(ls) != 2 || !ls[0].NoNL || !ls[1].NoNL {
		t.Errorf("no-newline not marked: %+v", ls)
	}
}

func TestParseUnifiedDiffAddAndDelete(t *testing.T) {
	add := parseUnifiedDiff([]byte("@@ -0,0 +1,2 @@\n+x\n+y\n"))
	if add.Added != 2 || add.Removed != 0 {
		t.Errorf("add = %+v", add)
	}
	del := parseUnifiedDiff([]byte("@@ -1,2 +0,0 @@\n-x\n-y\n"))
	if del.Removed != 2 || del.Added != 0 {
		t.Errorf("del = %+v", del)
	}
	if empty := parseUnifiedDiff(nil); len(empty.Hunks) != 0 {
		t.Errorf("empty = %+v", empty)
	}
}

func TestScorePath(t *testing.T) {
	nameHit, _ := scorePath("src/util/helper.go", "helper.go", "help")
	pathHit, _ := scorePath("src/util/helper.go", "helper.go", "util")
	subHit, ok := scorePath("src/util/helper.go", "helper.go", "hpr")
	if !ok || !(nameHit > pathHit && pathHit > subHit) {
		t.Errorf("scores name=%d path=%d sub=%d", nameHit, pathHit, subHit)
	}
	if _, ok := scorePath("a/b.go", "b.go", "zzz"); ok {
		t.Error("no match should be ok=false")
	}
	if _, ok := scorePath("a/b.go", "b.go", ""); !ok {
		t.Error("empty query should match everything")
	}
	// Unicode filename, fuzzy by rune.
	if !subsequence("café-notes.md", "café") || !subsequence("café-notes.md", "cfé") {
		t.Error("rune-aware subsequence failed")
	}
	if subsequence("abc", "abcd") {
		t.Error("longer query cannot be a subsequence")
	}
}

func TestOIDHelpers(t *testing.T) {
	sha1 := "0123456789abcdef0123456789abcdef01234567"
	if !hexOID(sha1) || !hexOID(sha1+sha1[:24]) {
		t.Error("valid oids rejected")
	}
	for _, bad := range []string{"", "xyz", "0123", sha1 + "0", "0123456789ABCDEF0123456789abcdef01234567"} {
		if hexOID(bad) {
			t.Errorf("hexOID(%q) should be false", bad)
		}
	}
	if !zeroOID("0000000000000000000000000000000000000000") || zeroOID(sha1) {
		t.Error("zeroOID wrong")
	}
}

func TestParseRawRecords(t *testing.T) {
	zero := "0000000000000000000000000000000000000000"
	a, b := "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	// A modify, an add (zero src), and a rename (old then new path).
	fields := []string{
		":100644 100644 " + a + " " + b + " M", "mod.txt",
		":000000 100644 " + zero + " " + b + " A", "new.txt",
		":100644 100644 " + a + " " + b + " R100", "old name.txt", "new name.txt",
	}
	recs := parseRawRecords(fields)
	if len(recs) != 3 {
		t.Fatalf("records = %+v", recs)
	}
	if recs[0].Path != "mod.txt" || recs[0].Src != a || recs[0].Dst != b {
		t.Errorf("modify = %+v", recs[0])
	}
	if recs[1].Path != "new.txt" || recs[1].Src != "" || recs[1].Dst != b {
		t.Errorf("add should have an empty src: %+v", recs[1])
	}
	r := recs[2]
	if r.Status[0] != 'R' || r.Orig != "old name.txt" || r.Path != "new name.txt" {
		t.Errorf("rename = %+v", r)
	}
	if got, ok := findRec(recs, "new name.txt"); !ok || got.Orig != "old name.txt" {
		t.Errorf("findRec rename = %+v %v", got, ok)
	}
}

func TestStatusWords(t *testing.T) {
	cases := []struct {
		x, y        byte
		word, short string
	}{
		{'M', '.', "modified", "M"},
		{'.', 'M', "modified", "M"},
		{'A', '.', "added", "A"},
		{'.', 'D', "deleted", "D"},
		{'R', '.', "renamed", "R"},
		{'M', 'M', "modified", "MM"},
	}
	for _, c := range cases {
		w, sh := statusWords(c.x, c.y)
		if w != c.word || sh != c.short {
			t.Errorf("statusWords(%c,%c) = %q,%q want %q,%q", c.x, c.y, w, sh, c.word, c.short)
		}
	}
}

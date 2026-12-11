package codeview

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Reading a root. Each call opens the root's directory, reaches everything through os.Root
// (which refuses any path, symlinks included, that leads outside the directory), checks on
// Linux where the kernel actually opened the file, and closes all it opened before returning.
// Nothing stays open, cached or watched between calls; reads are bounded.

const (
	maxFileBytes      = 1 << 20   // the part of a file the view shows
	maxHighlightBytes = 256 << 10 // larger files are shown without colors
	maxFileLines      = 10000     // bound rendered rows for newline-heavy files
	maxDirEntries     = 2000      // entries listed per directory
	maxPathBytes      = 4096
	binarySniffBytes  = 8000 // as Git does: a NUL byte in the first 8000 bytes means binary
)

var (
	errReplaced   = errors.New("the directory at this root's path was replaced after the link was made; ask for a new link")
	errGone       = errors.New("this root's directory no longer exists")
	errNotFound   = errors.New("no such file or directory in this root")
	errBadPath    = errors.New("invalid path")
	errNotDir     = errors.New("not a directory")
	errIsDir      = errors.New("a directory, not a file")
	errNotRegular = errors.New("not a regular file: special files are not read")
)

// openRoot opens a registered root, after checking that the directory at its path is still
// the one registered (and, for a Git working tree, still the same repository).
func openRoot(e rootEntry) (*os.Root, error) {
	if e.Replaced != nil {
		return nil, errReplaced
	}
	fi, err := os.Lstat(e.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errGone
	}
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, errReplaced // a symlink or a file took the directory's place
	}
	r, err := os.OpenRoot(e.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errGone
	}
	if err != nil {
		return nil, err
	}
	if err := checkIdentity(r, e); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

func checkIdentity(r *os.Root, e rootEntry) error {
	d, err := r.OpenFile(".", openDirFlags, 0)
	if err != nil {
		return err
	}
	id, err := identityOfFile(d)
	d.Close()
	if err != nil {
		return err
	}
	if !e.Dir.same(id) {
		return errReplaced
	}
	if e.Git != nil {
		gd, ok := gitDir(e.Path)
		if !ok {
			return errReplaced
		}
		gid, err := identityOfPath(gd)
		if err != nil || !e.Git.same(gid) {
			return errReplaced
		}
	}
	return nil
}

// cleanRel turns a path from a request into a clean slash-separated path inside the root
// ("." for the root itself). Absolute paths, ".." and Git's own data are refused.
func cleanRel(p string) (string, error) {
	if len(p) > maxPathBytes || strings.IndexByte(p, 0) >= 0 || strings.HasPrefix(p, "/") {
		return "", errBadPath
	}
	p = strings.TrimRight(p, "/")
	if p == "" || p == "." {
		return ".", nil
	}
	c := path.Clean(p)
	if !filepath.IsLocal(filepath.FromSlash(c)) {
		return "", errBadPath
	}
	for _, el := range strings.Split(c, "/") {
		if isGitName(el) {
			return "", errNotFound
		}
	}
	return c, nil
}

// checkInside makes sure the kernel opened f inside the root and outside Git's data,
// whatever symlinks led there. Where that cannot be told, os.Root's own check stands.
func checkInside(f *os.File, rootPath string) error {
	p, ok := openedPath(f)
	if !ok {
		return nil
	}
	if !within(p, rootPath) {
		return errNotFound
	}
	rel, err := filepath.Rel(rootPath, p)
	if err != nil {
		return errNotFound
	}
	for _, el := range strings.Split(filepath.ToSlash(rel), "/") {
		if isGitName(el) {
			return errNotFound
		}
	}
	return nil
}

// statErr turns an os.Root error into what the view says: anything outside the root reads
// as not found.
func statErr(err error) error {
	switch {
	case errors.Is(err, fs.ErrPermission):
		return fs.ErrPermission
	default:
		return errNotFound
	}
}

type dirEntry struct {
	Name   string `json:"name"`
	Type   string `json:"type"` // "dir", "file", "link" or "other" (a FIFO, socket or device: never opened)
	Size   int64  `json:"size,omitempty"`
	Target string `json:"target,omitempty"` // a link's: "dir", "file", "other", "broken" or "outside" (leaves the root)
}

type dirView struct {
	Path      string     `json:"path"`
	Entries   []dirEntry `json:"entries"`
	Truncated bool       `json:"truncated,omitempty"` // more than maxDirEntries entries: only some are listed
}

// listDir lists one directory of the root, directories first. Git's data is left out.
func listDir(r *os.Root, rootPath, rel string) (*dirView, error) {
	fi, err := r.Stat(rel)
	if err != nil {
		return nil, statErr(err)
	}
	if !fi.IsDir() {
		return nil, errNotDir
	}
	f, err := r.OpenFile(rel, openDirFlags, 0)
	if err != nil {
		return nil, statErr(err)
	}
	defer f.Close()
	if err := checkInside(f, rootPath); err != nil {
		return nil, err
	}
	des, err := f.ReadDir(maxDirEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, statErr(err)
	}
	v := &dirView{Path: rel, Entries: []dirEntry{}}
	if len(des) > maxDirEntries {
		des, v.Truncated = des[:maxDirEntries], true
	}
	for _, de := range des {
		name := de.Name()
		if isGitName(name) {
			continue
		}
		e := dirEntry{Name: name}
		switch t := de.Type(); {
		case t.IsDir():
			e.Type = "dir"
		case t.IsRegular():
			e.Type = "file"
			if info, err := de.Info(); err == nil {
				e.Size = info.Size()
			}
		case t&fs.ModeSymlink != 0:
			e.Type = "link"
			st, err := r.Stat(path.Join(rel, name))
			switch {
			case err == nil && st.IsDir():
				e.Target = "dir"
			case err == nil && st.Mode().IsRegular():
				e.Target, e.Size = "file", st.Size()
			case err == nil:
				e.Target = "other"
			case errors.Is(err, fs.ErrNotExist):
				e.Target = "broken"
			default:
				e.Target = "outside"
			}
		default:
			e.Type = "other"
		}
		v.Entries = append(v.Entries, e)
	}
	sort.Slice(v.Entries, func(i, j int) bool {
		a, b := v.Entries[i], v.Entries[j]
		if da, db := a.isDir(), b.isDir(); da != db {
			return da
		}
		if la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name); la != lb {
			return la < lb
		}
		return a.Name < b.Name
	})
	return v, nil
}

func (e dirEntry) isDir() bool { return e.Type == "dir" || (e.Type == "link" && e.Target == "dir") }

type fileView struct {
	Path      string   `json:"path"`
	Size      int64    `json:"size"`
	Lang      string   `json:"lang,omitempty"`
	Binary    bool     `json:"binary,omitempty"`
	Truncated bool     `json:"truncated,omitempty"` // only the first maxFileBytes (whole lines) are shown
	Text      string   `json:"text"`
	Lines     int      `json:"lines"`
	Tokens    []int    `json:"tokens,omitempty"` // colored ranges: [start, length, kind, …] in UTF-16 units
	Kinds     []string `json:"kinds,omitempty"`  // the style class of each kind
	Plain     string   `json:"plain,omitempty"`  // why the text has no colors
}

// readFile reads a regular file of the root, at most maxFileBytes of it. FIFOs, sockets and
// devices are refused without being opened for reading, and the open itself never waits.
func readFile(r *os.Root, rootPath, rel string) (*fileView, error) {
	if rel == "." {
		return nil, errIsDir
	}
	fi, err := r.Stat(rel)
	if err != nil {
		return nil, statErr(err)
	}
	if fi.IsDir() {
		return nil, errIsDir
	}
	if !fi.Mode().IsRegular() {
		return nil, errNotRegular
	}
	f, err := r.OpenFile(rel, openFileFlags, 0)
	if err != nil {
		return nil, statErr(err)
	}
	defer f.Close()
	if err := checkInside(f, rootPath); err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() { // swapped since the Stat above
		return nil, errNotRegular
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, err
	}
	return buildFileView(rel, st.Size(), b), nil
}

// buildFileView renders raw bytes (at most maxFileBytes+1 read) as a file view: it bounds the
// shown text by bytes and lines, detects a binary file by a NUL in the first bytes, and colors
// the text when the type is known and small enough. size is the file's real size on disk, or
// the blob's size for content read from Git.
func buildFileView(rel string, size int64, b []byte) *fileView {
	v := &fileView{Path: rel, Size: size}
	if len(b) > maxFileBytes {
		b, v.Truncated = b[:maxFileBytes], true
		if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
			b = b[:i+1]
		}
	}
	if bytes.IndexByte(b[:min(len(b), binarySniffBytes)], 0) >= 0 {
		v.Binary = true
		return v
	}
	// Rendering creates one DOM row per line. Bound both bytes and rows.
	offset := 0
	for lines := 0; lines < maxFileLines; lines++ {
		i := bytes.IndexByte(b[offset:], '\n')
		if i < 0 {
			offset = len(b)
			break
		}
		offset += i + 1
	}
	if offset < len(b) {
		b, v.Truncated = b[:offset], true
	}
	v.Text = string(b)
	v.Lines = countLines(v.Text)
	lang := detectLang(path.Base(rel), v.Text)
	v.Lang = langNames[lang]
	switch {
	case lang == "":
	case len(v.Text) > maxHighlightBytes:
		v.Plain = "too large to color"
	default:
		v.Tokens, v.Kinds = highlight(lang, v.Text), kindClass
	}
	return v
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

package filegateway

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Storage layout under the root (all directories 0700, files 0600):
//
//	inbox/<id>/                 the browser's own transfers (Personal Inbox)
//	sessions/<session>/<id>/    an agent session's transfers
//	partial/<random>.part       uploads still being received
//	meta/<id>.json              each transfer's record, written atomically
type record struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Kind         string   `json:"kind"`
	Access       string   `json:"access"`
	Sensitive    bool     `json:"sensitive"`
	Status       string   `json:"status"`
	CreatedAt    int64    `json:"created_at"`
	PublishedAt  int64    `json:"published_at,omitempty"`
	ExpiresAt    int64    `json:"expires_at"`
	SessionID    string   `json:"session_id,omitempty"`
	SessionTitle string   `json:"session_title,omitempty"`
	Message      string   `json:"message,omitempty"`
	MinFiles     int      `json:"min_files,omitempty"`
	MaxFiles     int      `json:"max_files,omitempty"`
	Extensions   []string `json:"extensions,omitempty"`

	busy int // data operations in flight; cleanup skips the record while > 0
	puts int // uploads in flight; complete waits for them
}

type fileInfo struct {
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	ModifiedAt int64  `json:"modified_at"`
}

var errUnsafe = errors.New("unsafe storage entry")

func newGateway(root string, lim limits) (*gateway, error) {
	if !filepath.IsAbs(root) {
		return nil, errors.New("filegateway: root must be absolute")
	}
	root = filepath.Clean(root)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("filegateway: create root: %w", err)
	}
	for _, d := range []string{"", "inbox", "sessions", "partial", "meta"} {
		p := filepath.Join(root, d)
		if err := os.Mkdir(p, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("filegateway: create storage: %w", err)
		}
		if err := realDir(p); err != nil {
			return nil, fmt.Errorf("filegateway: storage directory: %w", err)
		}
		if err := os.Chmod(p, 0o700); err != nil {
			return nil, fmt.Errorf("filegateway: storage directory: %w", err)
		}
	}
	g := &gateway{
		root: root, lim: lim, now: time.Now, freeSpace: statfsFree,
		sem: make(chan struct{}, lim.maxConcurrent), ranges: make(chan struct{}, lim.maxRanges),
		recs: map[string]*record{}, partials: map[string]bool{},
	}
	g.load()
	g.handler = g.routes()
	return g, nil
}

func statfsFree(p string) (int64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(p, &s); err != nil {
		return 0, err
	}
	return int64(s.Bavail) * int64(s.Bsize), nil
}

func realDir(p string) error {
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return errUnsafe
	}
	return nil
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// load reads the records kept on disk; one that is invalid or whose directory is gone is
// left for cleanup.
func (g *gateway) load() {
	ents, _ := os.ReadDir(filepath.Join(g.root, "meta"))
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !idRE.MatchString(id) || !e.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(g.root, "meta", e.Name()))
		if err != nil {
			continue
		}
		var rec record
		dec := json.NewDecoder(strings.NewReader(string(data)))
		dec.DisallowUnknownFields()
		if dec.Decode(&rec) != nil || rec.ID != id || !validRecord(&rec) {
			continue
		}
		if _, err := g.safeDir(&rec); err != nil {
			continue
		}
		g.recs[id] = &rec
	}
}

func validRecord(r *record) bool {
	if r.SessionID != "" && !sessionRE.MatchString(r.SessionID) {
		return false
	}
	switch r.Kind {
	case kindMount, kindUpload, kindDownload:
	default:
		return false
	}
	switch r.Status {
	case statusActive, statusCompleted, statusUnmounted, statusStaging:
	default:
		return false
	}
	return r.Access == accessUpload || r.Access == accessDownload || r.Access == accessBoth
}

func (g *gateway) dirParts(r *record) []string {
	if r.SessionID == "" {
		return []string{"inbox", r.ID}
	}
	return []string{"sessions", r.SessionID, r.ID}
}

func (g *gateway) dirPath(r *record) string {
	return filepath.Join(append([]string{g.root}, g.dirParts(r)...)...)
}

// safeDir returns the record's directory after checking that no part of it below the root
// is a symlink or anything but a directory.
func (g *gateway) safeDir(r *record) (string, error) {
	p := g.root
	for _, c := range g.dirParts(r) {
		p = filepath.Join(p, c)
		if err := realDir(p); err != nil {
			return "", err
		}
	}
	return p, nil
}

// makeDir creates a new record's directory. Every directory above it is opened without
// following symlinks, so a replaced inbox, sessions or session directory is refused.
func (g *gateway) makeDir(r *record) error {
	parts := g.dirParts(r)
	parent, err := g.openChain(parts[:len(parts)-1], r.SessionID != "")
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Mkdir(parts[len(parts)-1], 0o700)
}

// openChain opens the directory root/parts... as an os.Root, refusing any component that is
// a symlink or not a directory. With create, the last component is made if missing.
func (g *gateway) openChain(parts []string, create bool) (*os.Root, error) {
	cur, err := os.OpenRoot(g.root)
	if err != nil {
		return nil, err
	}
	for i, c := range parts {
		if create && i == len(parts)-1 {
			if err := cur.Mkdir(c, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				cur.Close()
				return nil, err
			}
		}
		next, err := openSubdir(cur, c)
		cur.Close()
		if err != nil {
			return nil, err
		}
		cur = next
	}
	return cur, nil
}

// openSubdir opens name in parent as an os.Root only if it is a real directory: not a
// symlink, and the directory opened is the one examined.
func openSubdir(parent *os.Root, name string) (*os.Root, error) {
	li, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !li.IsDir() {
		return nil, errUnsafe
	}
	sub, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	si, err := sub.Stat(".")
	if err != nil || !os.SameFile(li, si) {
		sub.Close()
		return nil, errUnsafe
	}
	return sub, nil
}

// singleLink reports whether fi is a regular file with exactly one link. A file hard-linked
// into storage from elsewhere is never listed, served or chmodded.
func singleLink(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return fi.Mode().IsRegular() && ok && st.Nlink == 1
}

func (g *gateway) metaPath(id string) string {
	return filepath.Join(g.root, "meta", id+".json")
}

// writeMeta replaces the record's metadata atomically (temporary file, fsync, rename).
func (g *gateway) writeMeta(r *record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp := filepath.Join(g.root, "meta", ".tmp-"+randHex(8))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, g.metaPath(r.ID))
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// files lists the regular files with valid names in the record's directory, by name.
// Symlinks, subdirectories and special files are not part of a transfer.
func (g *gateway) files(r *record) ([]fileInfo, error) {
	dir, err := g.safeDir(r)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	ents, err := f.ReadDir(g.lim.maxListed)
	if err != nil && len(ents) == 0 && !errors.Is(err, io.EOF) {
		return nil, err
	}
	out := []fileInfo{}
	for _, e := range ents {
		if !e.Type().IsRegular() || !validName(e.Name()) {
			continue
		}
		fi, err := e.Info()
		if err != nil || !singleLink(fi) {
			continue
		}
		out = append(out, fileInfo{Name: e.Name(), Size: fi.Size(), ModifiedAt: fi.ModTime().UnixMilli()})
	}
	slices.SortFunc(out, func(a, b fileInfo) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// openRegular opens name in dir for reading through os.Root, refusing symlinks and
// anything but a regular file.
func openRegular(dir, name string) (*os.File, os.FileInfo, error) {
	if !validName(name) {
		return nil, nil, errUnsafe
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	li, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !li.Mode().IsRegular() {
		return nil, nil, errUnsafe
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil || !singleLink(fi) || !os.SameFile(li, fi) {
		f.Close()
		return nil, nil, errUnsafe
	}
	return f, fi, nil
}

// freeze makes a snapshot read-only: its files 0400 and its directory 0500.
func (g *gateway) freeze(r *record) error {
	dir, err := g.safeDir(r)
	if err != nil {
		return err
	}
	list, err := g.files(r)
	if err != nil {
		return err
	}
	for _, fi := range list {
		f, _, err := openRegular(dir, fi.Name)
		if err != nil {
			return err
		}
		err = f.Chmod(0o400)
		f.Close()
		if err != nil {
			return err
		}
	}
	dr, err := g.openChain(g.dirParts(r), false)
	if err != nil {
		return err
	}
	defer dr.Close()
	d, err := dr.Open(".")
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Chmod(0o500)
}

// removeTree deletes a storage entry: a directory (made writable first) or anything else.
func removeTree(p string) error {
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if fi.IsDir() {
		_ = os.Chmod(p, 0o700)
	}
	return os.RemoveAll(p)
}

// removeDir deletes the record's directory. The directories above it are opened without
// following symlinks; if one is unsafe nothing is removed. A directory already gone is not
// an error.
func (g *gateway) removeDir(r *record) error {
	parts := g.dirParts(r)
	parent, err := g.openChain(parts[:len(parts)-1], false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer parent.Close()
	err = removeIn(parent, parts[len(parts)-1], 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// removeIn deletes name in parent: a symlink or file itself, a directory (made writable
// through its own descriptor) with its contents. It never follows a symlink.
func removeIn(parent *os.Root, name string, depth int) error {
	li, err := parent.Lstat(name)
	if err != nil {
		return err
	}
	if !li.IsDir() {
		return parent.Remove(name)
	}
	if depth > 16 {
		return errUnsafe
	}
	sub, err := openSubdir(parent, name)
	if err != nil {
		return err
	}
	err = func() error {
		defer sub.Close()
		d, err := sub.Open(".")
		if err != nil {
			return err
		}
		defer d.Close()
		if err := d.Chmod(0o700); err != nil {
			return err
		}
		ents, err := d.ReadDir(-1)
		if err != nil {
			return err
		}
		for _, e := range ents {
			if err := removeIn(sub, e.Name(), depth+1); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	}()
	if err != nil {
		return err
	}
	return parent.Remove(name)
}

// drop deletes a record's directory and metadata and forgets it. If the directory cannot be
// removed safely, the record is kept (so it is not orphaned) and the error returned. Callers
// hold g.mu.
func (g *gateway) drop(r *record) error {
	if err := g.removeDir(r); err != nil {
		return err
	}
	delete(g.recs, r.ID)
	if err := os.Remove(g.metaPath(r.ID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err // the directory is gone; the metadata is an orphan for cleanup
	}
	return nil
}

// rotate gives a record a new id: new metadata, then the directory renamed, then the old
// metadata removed. A crash in between leaves only an orphan for cleanup. Callers hold g.mu.
func (g *gateway) rotate(r *record) error {
	oldID, oldDir := r.ID, g.dirPath(r)
	r.ID = randHex(16)
	if err := g.writeMeta(r); err != nil {
		r.ID = oldID
		return err
	}
	if err := os.Rename(oldDir, g.dirPath(r)); err != nil {
		os.Remove(g.metaPath(r.ID))
		r.ID = oldID
		return err
	}
	os.Remove(g.metaPath(oldID))
	delete(g.recs, oldID)
	g.recs[r.ID] = r
	return nil
}

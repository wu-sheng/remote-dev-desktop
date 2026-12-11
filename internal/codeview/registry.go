package codeview

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"
)

// A root is a directory the code view shows, known by an opaque id (the {id} of
// /code-view/{id}). Ids are random, so they say nothing about the path, and kept in a file in
// desktop-server's private state directory, so they stay the same across sessions and
// restarts. One id names one directory: two worktrees of a repository are two roots, and a
// checkout removed and made again at the same path is a new root with a new id. The old id
// then reports that its checkout was replaced instead of showing the new one.
//
// desktop-server and the MCP processes agents start all write the file: each change is made
// under an exclusive lock on a file beside it and lands by an atomic rename, so a reader never
// sees half a write and needs no lock.

const (
	registryName   = "code-view-roots.json"
	lockName       = "code-view-roots.lock"
	maxRetired     = 256 // replaced roots kept, so their ids say "replaced" rather than "unknown"
	maxSessions    = 512 // sessions with secondary roots
	maxPerSession  = 32  // secondary roots per session
	registryFormat = 1
)

// idPattern is the shape of a root id: 16 characters of lowercase base32 (80 random bits).
var idPattern = regexp.MustCompile(`^[a-z2-7]{16}$`)

func validID(id string) bool { return idPattern.MatchString(id) }

var idEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

type rootEntry struct {
	ID       string     `json:"id"`
	Path     string     `json:"path"`
	Dir      identity   `json:"dir"`
	Git      *identity  `json:"git,omitempty"` // the Git directory, for a Git working tree
	Created  time.Time  `json:"created"`
	Replaced *time.Time `json:"replaced,omitempty"` // when another directory took the path
}

// sessionEntry lists the roots registered for an aoe session besides its own directory.
type sessionEntry struct {
	Secondary []string  `json:"secondary"` // root ids, oldest first
	Updated   time.Time `json:"updated"`
}

type registryData struct {
	Version  int                     `json:"version"`
	Roots    []rootEntry             `json:"roots"`
	Sessions map[string]sessionEntry `json:"sessions,omitempty"`
}

// registry is the root list on disk, read through a cache that follows the file.
type registry struct {
	dir string
	now func() time.Time

	mu    sync.Mutex
	stamp string
	data  *registryData
}

func newRegistry(dir string, now func() time.Time) *registry {
	return &registry{dir: dir, now: now}
}

func (r *registry) file() string { return filepath.Join(r.dir, registryName) }

func fileStamp(fi os.FileInfo) string {
	return strconv.FormatUint(inode(fi), 10) + "/" + strconv.FormatInt(fi.Size(), 10) + "/" +
		strconv.FormatInt(fi.ModTime().UnixNano(), 10)
}

// read returns the current contents: the cached copy unless the file changed since.
func (r *registry) read() (*registryData, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fi, err := os.Stat(r.file())
	if errors.Is(err, fs.ErrNotExist) {
		r.stamp, r.data = "", &registryData{Version: registryFormat}
		return r.data, nil
	}
	if err != nil {
		return nil, err
	}
	if st := fileStamp(fi); st != r.stamp || r.data == nil {
		d, err := r.load()
		if err != nil {
			return nil, err
		}
		r.stamp, r.data = st, d
	}
	return r.data, nil
}

func (r *registry) load() (*registryData, error) {
	b, err := readSmall(r.file(), 64<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return &registryData{Version: registryFormat}, nil
	}
	if err != nil {
		return nil, err
	}
	var d registryData
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	if d.Version > registryFormat {
		return nil, errors.New("code view registry is from a newer desktop-server")
	}
	return &d, nil
}

// lookup finds a root by id.
func (r *registry) lookup(id string) (rootEntry, bool, error) {
	d, err := r.read()
	if err != nil {
		return rootEntry{}, false, err
	}
	for _, e := range d.Roots {
		if e.ID == id {
			return e, true, nil
		}
	}
	return rootEntry{}, false, nil
}

// live finds the current (not replaced) root registered for an absolute path.
func (r *registry) live(path string) (rootEntry, bool, error) {
	d, err := r.read()
	if err != nil {
		return rootEntry{}, false, err
	}
	for _, e := range d.Roots {
		if e.Path == path && e.Replaced == nil {
			return e, true, nil
		}
	}
	return rootEntry{}, false, nil
}

// secondary lists the roots registered for an aoe session besides its own directory.
func (r *registry) secondary(session string) ([]rootEntry, error) {
	d, err := r.read()
	if err != nil {
		return nil, err
	}
	var out []rootEntry
	for _, id := range d.Sessions[session].Secondary {
		for _, e := range d.Roots {
			if e.ID == id && e.Replaced == nil {
				out = append(out, e)
			}
		}
	}
	return out, nil
}

// register returns the root for the probed directory, adding it if the path is new or the
// directory there is not the one registered before. With a session, the root is added to the
// session's secondary roots.
func (r *registry) register(p probe, session string) (rootEntry, error) {
	// Most calls find the root as it was: answer from the cached file, without the lock.
	if d, err := r.read(); err == nil {
		for _, e := range d.Roots {
			if e.Path == p.path && e.Replaced == nil && e.Dir.same(p.dir) && (e.Git == nil) == (p.git == nil) &&
				(e.Git == nil || e.Git.same(*p.git)) && (session == "" || contains(d.Sessions[session].Secondary, e.ID)) {
				return e, nil
			}
		}
	}
	var out rootEntry
	err := r.update(func(d *registryData) bool {
		changed := false
		now := r.now().UTC()
		idx, retired := -1, ""
		for i, e := range d.Roots {
			if e.Path == p.path && e.Replaced == nil {
				idx = i
				break
			}
		}
		if idx >= 0 {
			e := &d.Roots[idx]
			switch {
			case !e.Dir.same(p.dir), e.Git != nil && (p.git == nil || !e.Git.same(*p.git)):
				// Another directory, or another repository, at the same path: retire the old id.
				retired, e.Replaced, idx = e.ID, &now, -1
			case e.Git == nil && p.git != nil:
				e.Git = p.git // the directory became a Git working tree
				changed = true
			}
		}
		if idx < 0 {
			d.Roots = append(d.Roots, rootEntry{ID: newID(d), Path: p.path, Dir: p.dir, Git: p.git, Created: now})
			idx = len(d.Roots) - 1
			changed = true
		}
		out = d.Roots[idx]
		if retired != "" {
			replaceInSessions(d, retired, out.ID)
		}
		if session != "" && addSecondary(d, session, out.ID, now) {
			changed = true
		}
		if changed {
			prune(d)
		}
		return changed
	})
	return out, err
}

// update applies fn to the file's current contents under the lock and writes the result if
// fn reports a change.
func (r *registry) update(fn func(*registryData) bool) error {
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	lf, err := os.OpenFile(filepath.Join(r.dir, lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close() // closing releases the lock
	if err := lockFile(lf); err != nil {
		return err
	}
	d, err := r.load()
	if err != nil {
		return err
	}
	if d.Version == 0 {
		d.Version = registryFormat
	}
	if !fn(d) {
		return nil
	}
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(r.dir, ".code-view-roots-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op once renamed
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), r.file()); err != nil {
		return err
	}
	r.mu.Lock()
	r.stamp, r.data = "", nil // read again on next use
	r.mu.Unlock()
	return nil
}

func newID(d *registryData) string {
	for {
		var b [10]byte
		_, _ = rand.Read(b[:])
		id := idEncoding.EncodeToString(b[:])
		taken := false
		for _, e := range d.Roots {
			taken = taken || e.ID == id
		}
		if !taken {
			return id
		}
	}
}

func addSecondary(d *registryData, session, id string, now time.Time) bool {
	if d.Sessions == nil {
		d.Sessions = map[string]sessionEntry{}
	}
	s := d.Sessions[session]
	for _, have := range s.Secondary {
		if have == id {
			return false
		}
	}
	s.Secondary = append(s.Secondary, id)
	if len(s.Secondary) > maxPerSession {
		s.Secondary = s.Secondary[len(s.Secondary)-maxPerSession:]
	}
	s.Updated = now
	d.Sessions[session] = s
	return true
}

// replaceInSessions points the sessions that listed a replaced root at its successor.
func replaceInSessions(d *registryData, old, next string) {
	for k, s := range d.Sessions {
		var ids []string
		for _, id := range s.Secondary {
			if id == old {
				id = next
			}
			if !contains(ids, id) {
				ids = append(ids, id)
			}
		}
		s.Secondary = ids
		d.Sessions[k] = s
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// prune keeps the file bounded: the newest replaced roots, and the most recently updated sessions.
func prune(d *registryData) {
	var retired []int
	for i, e := range d.Roots {
		if e.Replaced != nil {
			retired = append(retired, i)
		}
	}
	if len(retired) > maxRetired {
		sort.Slice(retired, func(a, b int) bool {
			return d.Roots[retired[a]].Replaced.Before(*d.Roots[retired[b]].Replaced)
		})
		drop := map[int]bool{}
		for _, i := range retired[:len(retired)-maxRetired] {
			drop[i] = true
		}
		kept := d.Roots[:0]
		for i, e := range d.Roots {
			if !drop[i] {
				kept = append(kept, e)
			}
		}
		d.Roots = kept
	}
	if len(d.Sessions) > maxSessions {
		keys := make([]string, 0, len(d.Sessions))
		for k := range d.Sessions {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(a, b int) bool { return d.Sessions[keys[a]].Updated.After(d.Sessions[keys[b]].Updated) })
		for _, k := range keys[maxSessions:] {
			delete(d.Sessions, k)
		}
	}
}

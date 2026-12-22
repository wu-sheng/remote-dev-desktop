package demogateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Static environments. A publication may name an environment, one DNS label such as
// observability-local, to be served at https://<environment>.demo.<site>/ instead of its
// random <id> host, so an app's SSO client can register one fixed callback URL.
//
// The first publication of an environment reserves it for that publication's project: the
// common Git directory of its worktree (shared by every linked worktree of the repository), or
// the directory itself without Git. The reservation is kept on disk, one file per environment,
// and never ends on its own: no other project can have the environment, after unpublishing or
// a restart either.

// envStore keeps the reservations in dir, a directory of this user's with mode 0700: one file
// per environment, <environment>.json, mode 0600. A file appears whole or not at all (written
// to a temporary file, then hard-linked into place, which fails if the name exists), and one
// that cannot be read or does not check out refuses its environment to everyone.
type envStore struct{ dir, publications string }

type reservation struct {
	Environment string    `json:"environment"`
	Project     string    `json:"project"`
	ReservedAt  time.Time `json:"reserved_at"`
}

// errStore marks a reservation that could not be read or written: the control API reports
// it as 503, and nothing is published.
var errStore = errors.New("gateway state unavailable")

type storeError struct{ msg string }

func (e storeError) Error() string   { return e.msg }
func (e storeError) Is(t error) bool { return t == errStore }

const maxReservation = 8 << 10

// DefaultStateDir is the gateway's state directory: $XDG_STATE_HOME/remote-dev-desktop/demo-gateway,
// or ~/.local/state/remote-dev-desktop/demo-gateway; "" when neither can be found.
func DefaultStateDir() string {
	if d := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "remote-dev-desktop", "demo-gateway")
	}
	if h, err := os.UserHomeDir(); err == nil && filepath.IsAbs(h) {
		return filepath.Join(h, ".local", "state", "remote-dev-desktop", "demo-gateway")
	}
	return ""
}

// openEnvStore prepares <stateDir>/environments: made if missing, a real directory of this
// user's (not a symlink), mode 0700.
func openEnvStore(stateDir string) (*envStore, error) {
	if !filepath.IsAbs(stateDir) || filepath.Clean(stateDir) != stateDir {
		return nil, fmt.Errorf("state directory %q: want a clean absolute path", stateDir)
	}
	dir := filepath.Join(stateDir, "environments")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() || !ownedByMe(fi) {
		return nil, fmt.Errorf("%s: want a directory of this user's", dir)
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, err
		}
	}
	root, err := os.Lstat(stateDir)
	if err != nil || !root.IsDir() || !ownedByMe(root) || root.Mode().Perm()&0022 != 0 {
		return nil, fmt.Errorf("unsafe gateway state directory %s", stateDir)
	}
	return &envStore{dir: dir, publications: filepath.Join(stateDir, "publications.json")}, nil
}

func (s *envStore) path(env string) string { return filepath.Join(s.dir, env+".json") }

// get reads env's reservation; ok is false when there is none. Anything but a regular file of
// this user's holding exactly env's reservation is an error.
func (s *envStore) get(env string) (r reservation, ok bool, err error) {
	p := s.path(env)
	bad := func(why string) (reservation, bool, error) {
		return reservation{}, false, storeError{fmt.Sprintf("the reservation of environment %s (%s) %s; "+
			"nothing is published there until the operator fixes or removes it", env, p, why)}
	}
	fi, err := os.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return reservation{}, false, nil
	case err != nil:
		return bad("cannot be read")
	case !fi.Mode().IsRegular() || !ownedByMe(fi):
		return bad("is not a file of this user's")
	}
	f, err := os.Open(p)
	if err != nil {
		return bad("cannot be read")
	}
	defer f.Close()
	if ofi, err := f.Stat(); err != nil || !os.SameFile(fi, ofi) {
		return bad("changed while it was read")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxReservation+1))
	if err != nil || len(b) > maxReservation {
		return bad("cannot be read")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil || r.Environment != env || !cleanAbs(r.Project) {
		return bad("is not a valid reservation")
	}
	if _, err := dec.Token(); err != io.EOF { // only whitespace may follow the one object
		return bad("is not a valid reservation")
	}
	return r, true, nil
}

// reserve records env for project, unless env is reserved already: then the reservation there
// is returned, whoever made it.
func (s *envStore) reserve(env, project string, now time.Time) (reservation, error) {
	fail := func(err error) (reservation, error) {
		return reservation{}, storeError{fmt.Sprintf("cannot record the reservation of environment %s in %s: %v", env, s.dir, err)}
	}
	r := reservation{Environment: env, Project: project, ReservedAt: now.UTC()}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fail(err)
	}
	tmp, err := os.CreateTemp(s.dir, "."+env+".*.tmp") // 0600, O_EXCL
	if err != nil {
		return fail(err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(b, '\n'))
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fail(err)
	}
	if err := os.Link(tmp.Name(), s.path(env)); err != nil {
		if errors.Is(err, fs.ErrExist) {
			got, ok, gerr := s.get(env)
			if gerr != nil {
				return reservation{}, gerr
			}
			if ok {
				return got, nil
			}
		}
		return fail(err)
	}
	if d, err := os.Open(s.dir); err == nil { // the new name lasts a crash too
		_ = d.Sync()
		d.Close()
	}
	return r, nil
}

// cleanAbs: a clean absolute path of printable text.
func cleanAbs(p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p && displayable(p, 4096)
}

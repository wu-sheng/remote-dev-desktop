package codeview

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// identity tells one directory from another that later took its path: the inode and, where
// the file system records it, the birth time in nanoseconds (0 when unknown).
type identity struct {
	Dev   uint64 `json:"dev,omitempty"`
	Ino   uint64 `json:"ino"`
	Birth int64  `json:"birth,omitempty"`
}

// same reports whether two identities can be the same directory. With birth times on both
// sides, inode and birth time decide; the device number is left out then, as some file
// systems (btrfs, overlayfs, NFS) number their devices anew at each mount, and a reboot must
// not make every root look replaced. Without birth times, inode and device decide.
func (a identity) same(b identity) bool {
	if a.Ino != b.Ino {
		return false
	}
	if a.Birth != 0 && b.Birth != 0 {
		return a.Birth == b.Birth
	}
	return a.Dev == 0 || b.Dev == 0 || a.Dev == b.Dev
}

// probe is what registering a directory as a root records about it.
type probe struct {
	path string    // absolute, with no symlinks
	dir  identity  // the directory itself
	git  *identity // its Git directory, for a Git working tree
}

// policy decides which directories may become roots. Only project directories qualify: not
// the file system's root, not the home directory or a directory above it, and not the
// places that hold this workstation's configuration and credentials.
type policy struct {
	home  string // the user's home directory, absolute
	state string // desktop-server's own state directory
}

// privateHomeDirs are the home directory's entries that hold configuration, credentials or
// agent data, never project code. ~/.cache is not among them: aoe can put worktrees there.
var privateHomeDirs = []string{
	".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".config", ".local", ".password-store",
	".pki", ".netrc", ".mozilla", ".claude", ".codex", ".kiro", ".gemini", ".agent-of-empires",
}

// systemDirs hold the system's configuration and kernel interfaces, never project code.
var systemDirs = []string{"/proc", "/sys", "/dev", "/run", "/etc", "/boot"}

func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}

// errNotAllowed says why a directory cannot be a root.
type errNotAllowed struct{ why string }

func (e errNotAllowed) Error() string { return e.why }

// allow returns an error unless path (absolute, symlinks resolved) may be a root.
func (p policy) allow(path string) error {
	if path == string(filepath.Separator) || filepath.Dir(path) == path {
		return errNotAllowed{"the file system root is not shown"}
	}
	if p.home != "" && within(p.home, path) {
		return errNotAllowed{"the home directory and the directories above it are not shown"}
	}
	for _, d := range systemDirs {
		if within(path, d) {
			return errNotAllowed{"system directories are not shown"}
		}
	}
	if p.home != "" {
		for _, d := range privateHomeDirs {
			if within(path, filepath.Join(p.home, d)) {
				return errNotAllowed{"configuration and credential directories are not shown"}
			}
		}
	}
	if p.state != "" && within(path, p.state) {
		return errNotAllowed{"desktop-server's own state is not shown"}
	}
	return nil
}

// canonical resolves path (absolute, or relative to base) to the absolute directory it
// names, with every symlink resolved.
func canonical(path, base string) (string, error) {
	if path == "" {
		return "", errors.New("no directory given")
	}
	if strings.IndexByte(path, 0) >= 0 {
		return "", errors.New("invalid path")
	}
	if !filepath.IsAbs(path) {
		if base == "" {
			return "", errors.New("a relative path needs a base directory")
		}
		path = filepath.Join(base, path)
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	return filepath.Abs(real)
}

// probeDir records a directory that is about to become a root.
func probeDir(path string) (probe, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return probe{}, err
	}
	if !fi.IsDir() {
		return probe{}, fmt.Errorf("%s is not a directory", filepath.Base(path))
	}
	id, err := identityOfPath(path)
	if err != nil {
		return probe{}, err
	}
	pr := probe{path: path, dir: id}
	if gd, ok := gitDir(path); ok {
		if gid, err := identityOfPath(gd); err == nil {
			pr.git = &gid
		}
	}
	return pr, nil
}

// gitDir finds the Git directory of the working tree at root: root/.git itself, or for a
// linked worktree or submodule the directory its ".git" file names.
func gitDir(root string) (string, bool) {
	dotgit := filepath.Join(root, ".git")
	fi, err := os.Lstat(dotgit)
	if err != nil {
		return "", false
	}
	if fi.IsDir() {
		return dotgit, true
	}
	if !fi.Mode().IsRegular() {
		return "", false
	}
	b, err := readSmall(dotgit, 4096)
	if err != nil {
		return "", false
	}
	line, _, _ := strings.Cut(string(b), "\n")
	target, ok := strings.CutPrefix(strings.TrimSpace(line), "gitdir:")
	if target = strings.TrimSpace(target); !ok || target == "" {
		return "", false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	target = filepath.Clean(target)
	if st, err := os.Stat(target); err != nil || !st.IsDir() {
		return "", false
	}
	return target, true
}

// branch names the checked-out branch of the working tree at root ("" if not Git), or the
// short commit id when HEAD is detached.
func branch(root string) string {
	name, _ := gitHead(root)
	return name
}

// gitHead reads the HEAD of the working tree at root: the checked-out branch, or with
// detached set the short commit id HEAD points at. Both are empty when root is not Git or
// HEAD cannot be read.
func gitHead(root string) (name string, detached bool) {
	gd, ok := gitDir(root)
	if !ok {
		return "", false
	}
	gitRoot, err := os.OpenRoot(gd)
	if err != nil {
		return "", false
	}
	defer gitRoot.Close()
	f, err := gitRoot.OpenFile("HEAD", openFileFlags, 0)
	if err != nil {
		return "", false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 512 {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(f, 513))
	if err != nil {
		return "", false
	}
	head := strings.TrimSpace(string(b))
	if ref, ok := strings.CutPrefix(head, "ref: refs/heads/"); ok {
		head = ref
	} else {
		if len(head) != 40 && len(head) != 64 {
			return "", false
		}
		if _, err := hex.DecodeString(head); err != nil {
			return "", false
		}
		head, detached = head[:7], true
	}
	if len(head) > 200 || strings.ContainsFunc(head, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", false
	}
	return head, detached
}

// readSmall reads up to max bytes of a regular file without waiting on a FIFO or device.
func readSmall(path string, max int64) ([]byte, error) {
	f, err := os.OpenFile(path, openFileFlags, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	return io.ReadAll(io.LimitReader(f, max))
}

// hasGit tells whether dir holds a ".git" entry, the mark of a working tree's top.
func hasGit(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

// isGitName tells whether a path element names Git's own data, which the view never shows.
func isGitName(name string) bool { return strings.EqualFold(name, ".git") }

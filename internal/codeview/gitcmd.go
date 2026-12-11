package codeview

// The code view's Changes and filename search read a working tree through the installed git,
// never by reimplementing Git, and never by loading the checkout's own configuration, so no
// clean/smudge/process filter, hook, external diff or textconv that the checkout configures can
// run. Two invocation modes keep this safe:
//
//   - repo mode (runRepo) resolves refs only (rev-parse, merge-base, rev-list, symbolic-ref)
//     against the real Git directory. These are plumbing reads that run no filters or hooks.
//   - sterile mode (run) does everything that touches the index or working tree (status,
//     diff-index, diff-files, diff-tree, ls-files, cat-file) against a private throwaway Git
//     directory whose HEAD is pinned to the real HEAD commit, with the real index, objects and
//     work tree supplied through GIT_INDEX_FILE, GIT_OBJECT_DIRECTORY and GIT_WORK_TREE. Because
//     the config comes from the empty scratch directory (system and global config are /dev/null),
//     the checkout's own config is never read, so none of its helpers can run.
//
// Every invocation has a clean environment, no network or lazy fetch, --no-optional-locks and
// an index file that git is told not to refresh, so nothing is written to the checkout; a
// context deadline and a bounded output cap time and memory. Setup fails closed: if the scratch
// view cannot be built, the feature is unavailable rather than falling back to the repo config.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	gitTimeout       = 15 * time.Second
	maxGitOutput     = 16 << 20
	maxGitBlobBytes  = maxFileBytes
	maxChangeEntries = 5000
	maxFindFiles     = 20000
)

var (
	errGitMissing = errors.New("git is not installed")
	errGitRun     = errors.New("git could not read this working tree")
	errGitTooMuch = errors.New("the Git output is too large")
	errNotGitRoot = errors.New("this root is not a Git working tree")
	errGitSetup   = errors.New("the Git view could not be prepared")
)

var (
	gitPathOnce sync.Once
	gitPath     string
	gitPathErr  error
)

func findGit() (string, error) {
	gitPathOnce.Do(func() {
		if p, err := exec.LookPath("git"); err == nil {
			gitPath = p
			return
		}
		for _, p := range []string{"/usr/bin/git", "/usr/local/bin/git", "/bin/git"} {
			if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
				gitPath = p
				return
			}
		}
		gitPathErr = errGitMissing
	})
	return gitPath, gitPathErr
}

// gitTree runs git read-only against one checkout.
type gitTree struct {
	bin          string
	workTree     string // the validated checkout directory
	realGitDir   string // the checkout's own Git directory (for ref resolution)
	commonDir    string // the shared Git directory (refs, info/exclude)
	objectsDir   string // the shared object directory
	indexFile    string // the per-worktree index
	scratch      string // a private throwaway Git directory with a pinned HEAD
	headOID      string // the real HEAD commit, "" when unborn
	objectFormat string // "sha1" or "sha256"
}

// openGitTree prepares the sterile Git view for a validated root, failing closed if it cannot.
func openGitTree(rootPath string) (*gitTree, error) {
	bin, err := findGit()
	if err != nil {
		return nil, err
	}
	gd, ok := gitDir(rootPath)
	if !ok {
		return nil, errNotGitRoot
	}
	g := &gitTree{bin: bin, workTree: rootPath, realGitDir: gd}
	common := gd
	if cd := readTrimmedFile(filepath.Join(gd, "commondir"), 4096); cd != "" {
		if !filepath.IsAbs(cd) {
			cd = filepath.Clean(filepath.Join(gd, cd))
		}
		common = cd
	}
	g.commonDir = common
	g.objectsDir = filepath.Join(common, "objects")
	g.indexFile = filepath.Join(gd, "index")
	if _, err := os.Stat(g.indexFile); err != nil {
		// A fresh repository may keep its index in the common directory.
		if alt := filepath.Join(common, "index"); fileExists(alt) {
			g.indexFile = alt
		}
	}
	if err := g.buildScratch(); err != nil {
		g.Close()
		return nil, errGitSetup
	}
	return g, nil
}

// buildScratch creates the throwaway Git directory: an empty config matched to the repository's
// object format, empty objects and refs, and a HEAD pinned to the real HEAD commit (or an
// unborn ref when the branch has no commit yet).
func (g *gitTree) buildScratch() error {
	format := "sha1"
	if out, err := g.runRepo(context.Background(), true, "rev-parse", "--show-object-format"); err == nil {
		if f := strings.TrimSpace(string(out)); f == "sha256" {
			format = f
		}
	}
	g.objectFormat = format
	if out, err := g.runRepo(context.Background(), true, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err == nil {
		g.headOID = strings.TrimSpace(string(out))
	}
	dir, err := os.MkdirTemp("", "codeview-git-")
	if err != nil {
		return err
	}
	g.scratch = dir
	for _, sub := range []string{"objects", "refs", filepath.Join("refs", "heads"), "info"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0o700); err != nil {
			return err
		}
	}
	// Preserve the checkout's shared excludes (.git/info/exclude) so status and ls-files omit
	// the same files native git would. It is copied as plain data; no config is loaded from it.
	if g.commonDir != "" {
		copyBounded(filepath.Join(g.commonDir, "info", "exclude"), filepath.Join(dir, "info", "exclude"), 1<<20)
	}
	cfg := "[core]\n\trepositoryformatversion = 0\n\tbare = false\n"
	if format == "sha256" {
		cfg = "[core]\n\trepositoryformatversion = 1\n\tbare = false\n[extensions]\n\tobjectformat = sha256\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte(cfg), 0o600); err != nil {
		return err
	}
	head := "ref: refs/heads/__codeview_unborn__\n"
	if g.headOID != "" {
		head = g.headOID + "\n" // a detached HEAD at the real commit
	}
	return os.WriteFile(filepath.Join(dir, "HEAD"), []byte(head), 0o600)
}

func (g *gitTree) Close() {
	if g.scratch != "" {
		_ = os.RemoveAll(g.scratch)
		g.scratch = ""
	}
}

// sterileConfig is the config overrides shared by both modes: no hooks, no fsmonitor, no
// external diff or textconv, no pager, no automatic maintenance, no network, no submodule
// recursion, and no index refresh writes.
func sterileConfig() []string {
	return []string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "core.autocrlf=false",
		"-c", "core.pager=cat",
		"-c", "core.askpass=",
		"-c", "core.attributesFile=/dev/null",
		"-c", "diff.external=",
		"-c", "diff.autoRefreshIndex=false",
		"-c", "gc.auto=0",
		"-c", "maintenance.auto=false",
		"-c", "protocol.allow=never",
		"-c", "submodule.recurse=false",
		"-c", "uploadpack.allowFilter=false",
		"--no-optional-locks",
	}
}

func (g *gitTree) baseEnv() []string {
	return []string{
		"PATH=" + filepath.Dir(g.bin) + ":/usr/bin:/bin",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_ATTR_NOSYSTEM=1",
		"HOME=/nonexistent-desktop-codeview",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_ADVICE=0",
		"GIT_ALLOW_PROTOCOL=",
		"GIT_PROTOCOL_FROM_USER=0",
		"GIT_PAGER=cat",
		"LC_ALL=C",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(g.workTree),
	}
}

// sterileEnv is the environment for sterile mode: the scratch Git directory, the real index,
// objects and work tree, and nothing from the checkout's config.
func (g *gitTree) sterileEnv() []string {
	return append(g.baseEnv(),
		"GIT_DIR="+g.scratch,
		"GIT_WORK_TREE="+g.workTree,
		"GIT_INDEX_FILE="+g.indexFile,
		"GIT_OBJECT_DIRECTORY="+g.objectsDir,
	)
}

// run executes git in sterile mode: the scratch Git directory, the real index, objects and
// work tree. The checkout's own config is never read, so no configured helper can run.
func (g *gitTree) run(ctx context.Context, allowExit bool, args ...string) ([]byte, error) {
	return g.exec(ctx, g.sterileEnv(), g.workTree, allowExit, args)
}

// runRepo executes git against the real Git directory, for ref resolution only.
func (g *gitTree) runRepo(ctx context.Context, allowExit bool, args ...string) ([]byte, error) {
	env := append(g.baseEnv(), "GIT_DIR="+g.realGitDir, "GIT_WORK_TREE="+g.workTree)
	return g.exec(ctx, env, g.workTree, allowExit, args)
}

func (g *gitTree) exec(ctx context.Context, env []string, dir string, allowExit bool, args []string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	full := append(sterileConfig(), args...)
	cmd := exec.CommandContext(cctx, g.bin, full...)
	cmd.Env = env
	cmd.Dir = dir
	var out boundedBuffer
	out.limit = maxGitOutput
	cmd.Stdout = &out
	cmd.Stderr = nil
	err := cmd.Run()
	if out.over {
		return nil, errGitTooMuch
	}
	if cctx.Err() == context.DeadlineExceeded {
		return nil, errGitRun
	}
	if err != nil {
		if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && allowExit {
			return out.buf.Bytes(), nil
		}
		return nil, errGitRun
	}
	return out.buf.Bytes(), nil
}

// litPath makes a path a literal, top-relative Git pathspec, so no wildcard or pathspec magic
// in a file name is interpreted.
func litPath(rel string) string { return ":(top,literal)" + rel }

func readTrimmedFile(path string, max int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > max {
		return ""
	}
	b := make([]byte, fi.Size())
	n, _ := f.Read(b)
	return strings.TrimSpace(string(b[:n]))
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// copyBounded copies at most max bytes of a regular file src to dst; absence or any error is
// ignored (the exclude file is optional).
func copyBounded(src, dst string, max int64) {
	b, err := os.ReadFile(src)
	if err != nil {
		return
	}
	if int64(len(b)) > max {
		b = b[:max]
	}
	_ = os.WriteFile(dst, b, 0o600)
}

// boundedBuffer collects output up to limit bytes, then marks itself over and drops the rest.
type boundedBuffer struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.over {
		return len(p), nil
	}
	if b.buf.Len()+len(p) > b.limit {
		take := b.limit - b.buf.Len()
		if take > 0 {
			b.buf.Write(p[:take])
		}
		b.over = true
		return len(p), nil
	}
	return b.buf.Write(p)
}

// splitNUL splits git's -z output into fields, dropping a trailing empty field.
func splitNUL(b []byte) []string {
	s := strings.Split(string(b), "\x00")
	if n := len(s); n > 0 && s[n-1] == "" {
		s = s[:n-1]
	}
	return s
}

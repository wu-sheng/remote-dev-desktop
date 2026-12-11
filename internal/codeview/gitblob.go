package codeview

// Reading one side of a change. Committed and staged content comes from git cat-file, which
// returns the raw object and never runs a smudge or clean filter; working-tree content comes
// from the root's own file reader (os.Root, path-guarded). Both are bounded and rendered the
// same way as a normal file view (binary sniff, size and line caps, colors).

import (
	"context"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// catBlob reads a blob object by id, bounded, as a file view named rel. A zero or empty id
// gives an empty view (the absent side of an add or delete).
func (g *gitTree) catBlob(ctx context.Context, id, rel string) (*fileView, error) {
	if id == "" || zeroOID(id) {
		return &fileView{Path: rel, Text: ""}, nil
	}
	if !hexOID(id) {
		return nil, errGitRun
	}
	size := int64(-1)
	if out, err := g.run(ctx, true, "cat-file", "-s", id); err == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); err == nil {
			size = n
		}
	}
	data, err := g.catBlobBytes(ctx, id)
	if err != nil {
		return nil, err
	}
	if size < 0 {
		size = int64(len(data))
	}
	return buildFileView(rel, size, data), nil
}

// catBlobBytes streams up to maxFileBytes+1 of a blob in sterile mode (objects come from the
// shared object directory; the checkout config is never read), so a huge object cannot fill
// memory and no filter runs.
func (g *gitTree) catBlobBytes(ctx context.Context, id string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	full := append(sterileConfig(), "cat-file", "blob", id)
	cmd := exec.CommandContext(cctx, g.bin, full...)
	cmd.Env = g.sterileEnv()
	cmd.Dir = g.workTree
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errGitRun
	}
	if err := cmd.Start(); err != nil {
		return nil, errGitRun
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, maxGitBlobBytes+1))
	_, _ = io.Copy(io.Discard, stdout) // drain so git can exit
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, errGitRun
	}
	if waitErr != nil && len(data) == 0 {
		return nil, errGitRun
	}
	return data, nil
}

// workingBlob reads the working-tree side of a path from disk, through the root (path-guarded,
// bounded). A missing file gives an empty view (a deletion in the working tree).
func workingBlob(root *os.Root, rootPath, rel string) (*fileView, error) {
	v, err := readFile(root, rootPath, rel)
	if err != nil {
		switch {
		case err == errNotFound || os.IsNotExist(err):
			return &fileView{Path: rel, Text: ""}, nil
		default:
			return nil, err
		}
	}
	return v, nil
}

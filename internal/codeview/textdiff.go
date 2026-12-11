package codeview

// The Changes diff uses git's own unified diff, never a handwritten one. The two already
// validated and bounded byte sides (a committed/index blob read with cat-file, or a working
// file read through os.Root) are written to a private throwaway directory and compared with
// `git diff --no-index`, run with sterile config (system and global config /dev/null, no
// external diff or textconv, attributes off) in a directory that is not inside any repository.
// Nothing of the checkout's own configuration is involved, and nothing is written to it. The
// unified output is parsed into hunks; its size and hunk count are bounded.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	diffContextLines = 3
	maxDiffHunks     = 2000
	maxDiffLines     = 60000
)

// diffLine is one line in a hunk: op is " " (context), "-" (removed) or "+" (added); old and
// new are 1-based line numbers (0 when the line is absent on that side); noNL marks a line
// that has no trailing newline in its file.
type diffLine struct {
	Op   string `json:"op"`
	Old  int    `json:"old,omitempty"`
	New  int    `json:"new,omitempty"`
	Text string `json:"text"`
	NoNL bool   `json:"noNL,omitempty"`
}

type diffHunk struct {
	OldStart int        `json:"oldStart"`
	OldLines int        `json:"oldLines"`
	NewStart int        `json:"newStart"`
	NewLines int        `json:"newLines"`
	Lines    []diffLine `json:"lines"`
}

type diffResult struct {
	Hunks     []diffHunk `json:"hunks"`
	Added     int        `json:"added"`
	Removed   int        `json:"removed"`
	Truncated bool       `json:"truncated,omitempty"`
}

// textDiff compares two byte sides with git diff --no-index and returns the parsed hunks. The
// sides are written to a private temporary directory outside any repository; git is run with a
// sterile environment, so no checkout configuration, attribute, filter or external diff applies.
func (g *gitTree) textDiff(ctx context.Context, leftBytes, rightBytes []byte) (*diffResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	dir, err := os.MkdirTemp("", "codeview-diff-")
	if err != nil {
		return nil, errGitRun
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "a"), leftBytes, 0o600); err != nil {
		return nil, errGitRun
	}
	if err := os.WriteFile(filepath.Join(dir, "b"), rightBytes, 0o600); err != nil {
		return nil, errGitRun
	}
	cctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	args := append(sterileConfig(), "diff", "--no-index", "--no-color", "--no-ext-diff",
		"-U"+strconv.Itoa(diffContextLines), "--", "a", "b")
	cmd := exec.CommandContext(cctx, g.bin, args...)
	// A standalone environment: no GIT_DIR, so git treats the two files as plain paths.
	cmd.Env = []string{
		"PATH=" + filepath.Dir(g.bin) + ":/usr/bin:/bin",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_ATTR_NOSYSTEM=1",
		"HOME=/nonexistent-desktop-codeview",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_PAGER=cat",
		"LC_ALL=C",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir),
	}
	cmd.Dir = dir
	var out boundedBuffer
	out.limit = maxGitOutput
	cmd.Stdout = &out
	err = cmd.Run()
	if out.over {
		res := parseUnifiedDiff(out.buf.Bytes())
		res.Truncated = true
		return &res, nil
	}
	if cctx.Err() == context.DeadlineExceeded {
		return nil, errGitRun
	}
	if err != nil {
		// Exit status 1 just means the files differ; anything else is a real failure.
		if ee := (*exec.ExitError)(nil); !asExit(err, &ee) || ee.ExitCode() != 1 {
			return nil, errGitRun
		}
	}
	res := parseUnifiedDiff(out.buf.Bytes())
	return &res, nil
}

func asExit(err error, target **exec.ExitError) bool {
	if e, ok := err.(*exec.ExitError); ok {
		*target = e
		return true
	}
	return false
}

// parseUnifiedDiff turns `git diff` output into hunks, bounded in count and size.
func parseUnifiedDiff(b []byte) diffResult {
	var res diffResult
	lines := strings.Split(string(b), "\n")
	var cur *diffHunk
	oldNo, newNo := 0, 0
	total := 0
	flush := func() {
		if cur != nil {
			res.Hunks = append(res.Hunks, *cur)
			cur = nil
		}
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "@@") {
			flush()
			if len(res.Hunks) >= maxDiffHunks {
				res.Truncated = true
				break
			}
			h, os, ns, ok := parseHunkHeader(line)
			if !ok {
				continue
			}
			cur = &h
			oldNo, newNo = os, ns
			continue
		}
		if cur == nil {
			continue // headers before the first hunk
		}
		if line == "" {
			continue
		}
		switch line[0] {
		case ' ':
			cur.Lines = append(cur.Lines, diffLine{Op: " ", Old: oldNo, New: newNo, Text: line[1:]})
			oldNo++
			newNo++
		case '-':
			cur.Lines = append(cur.Lines, diffLine{Op: "-", Old: oldNo, Text: line[1:]})
			oldNo++
			res.Removed++
		case '+':
			cur.Lines = append(cur.Lines, diffLine{Op: "+", New: newNo, Text: line[1:]})
			newNo++
			res.Added++
		case '\\': // "\ No newline at end of file": mark the line just added
			if n := len(cur.Lines); n > 0 {
				cur.Lines[n-1].NoNL = true
			}
			continue
		default:
			// A line that is none of these ends the hunk body (e.g. the next file's header).
			flush()
			continue
		}
		total++
		if total >= maxDiffLines {
			res.Truncated = true
			break
		}
	}
	flush()
	return res
}

// parseHunkHeader parses "@@ -oldStart,oldLines +newStart,newLines @@ …".
func parseHunkHeader(line string) (diffHunk, int, int, bool) {
	// line: @@ -a,b +c,d @@ optional
	rest := line[2:]
	at := strings.Index(rest, "@@")
	if at < 0 {
		return diffHunk{}, 0, 0, false
	}
	spec := strings.TrimSpace(rest[:at])
	fields := strings.Fields(spec)
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "-") || !strings.HasPrefix(fields[1], "+") {
		return diffHunk{}, 0, 0, false
	}
	oldStart, oldLines := parseRange(fields[0][1:])
	newStart, newLines := parseRange(fields[1][1:])
	return diffHunk{OldStart: oldStart, OldLines: oldLines, NewStart: newStart, NewLines: newLines}, oldStart, newStart, true
}

// parseRange parses "start,count" or "start" (count defaults to 1).
func parseRange(s string) (start, count int) {
	count = 1
	if comma := strings.IndexByte(s, ','); comma >= 0 {
		start, _ = strconv.Atoi(s[:comma])
		count, _ = strconv.Atoi(s[comma+1:])
	} else {
		start, _ = strconv.Atoi(s)
	}
	return start, count
}

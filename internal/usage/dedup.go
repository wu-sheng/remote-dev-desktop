package usage

import (
	"os"
	"time"
)

// seenSet remembers which log file first counted each record, so a record that a resumed or
// forked session copies into another file is counted once per account. Entries expire with
// the reporting window, and records older than it are never added, so the set stays bounded
// however long a log lives.
type seenSet map[string]*seenEntry

type seenEntry struct {
	file    string
	session string // the agent session that made the record
	at      time.Time
	t       Totals // the largest values counted so far for the record
}

// forgetFiles drops the records the given files counted, in one pass over the set, before
// they are re-read or after they are gone.
func (s seenSet) forgetFiles(paths map[string]bool) {
	if len(paths) == 0 {
		return
	}
	for k, e := range s {
		if paths[e.file] {
			delete(s, k)
		}
	}
}

// expire drops records older than the reporting window.
func (s seenSet) expire(now time.Time) {
	start := retentionStart(now)
	for k, e := range s {
		if e.at.Before(start) {
			delete(s, k)
		}
	}
}

// retentionStart is where reporting begins: the start of the UTC hour 30 days ago. Records,
// files, de-duplication state and hourly buckets all use this one boundary, so a cold read
// of the logs reports what a long-running scan does.
func retentionStart(now time.Time) time.Time { return now.Add(-retention).UTC().Truncate(time.Hour) }

// tooOld tells whether a record or file is older than anything still reported.
func tooOld(at, now time.Time) bool { return at.Before(retentionStart(now)) }

// gone tells whether a log file known from an earlier scan has disappeared, aged out, or been
// replaced by another file at the same path. Sources forget such files before reading new
// ones, so a renamed or rotated file is counted afresh instead of skipped as a copy.
func gone(path string, inode uint64, now time.Time) bool {
	st, err := os.Stat(path)
	return err != nil || tooOld(st.ModTime(), now) || (inode != 0 && inodeOf(st) != inode)
}

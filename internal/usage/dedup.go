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
	file string
	at   time.Time
	t    Totals // the largest values counted so far for the record
}

// forgetFile drops the records a file counted, before it is re-read or after it is gone.
func (s seenSet) forgetFile(path string) {
	for k, e := range s {
		if e.file == path {
			delete(s, k)
		}
	}
}

// expire drops records older than the reporting window.
func (s seenSet) expire(now time.Time) {
	cut := now.Add(-retention)
	for k, e := range s {
		if e.at.Before(cut) {
			delete(s, k)
		}
	}
}

// tooOld tells whether a record or file is older than anything still reported.
func tooOld(at, now time.Time) bool { return at.Before(now.Add(-retention)) }

// gone tells whether a log file known from an earlier scan has disappeared or aged out.
// Sources forget such files before reading new ones, so a renamed or moved file is counted
// afresh under its new path instead of being skipped as a copy of the old one.
func gone(path string, now time.Time) bool {
	st, err := os.Stat(path)
	return err != nil || tooOld(st.ModTime(), now)
}

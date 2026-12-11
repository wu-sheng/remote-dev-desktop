package usage

import (
	"bytes"
	"io"
	"os"
	"time"
)

// maxLine bounds one JSONL record; longer lines (huge tool outputs) are skipped. Tests lower it.
var maxLine = 64 << 20

// sigLen is how many bytes before the read cursor are remembered to notice a file that
// was rewritten in place rather than appended to.
const sigLen = 64

// tailFile reads an append-only JSONL file incrementally: each call hands the complete
// lines added since the previous call to fn. It reports reset=true when the file shrank,
// was replaced, no longer holds the bytes it had before the cursor, or changed without
// growing; the caller must then drop what it derived from the old content.
type tailFile struct {
	path    string
	offset  int64
	inode   uint64
	sig     []byte // the last bytes read, ending at offset
	partial []byte
	skip    bool // inside an oversized line, dropping bytes until its end
	modTime time.Time
}

func (t *tailFile) read(fn func(line []byte)) (reset bool, err error) {
	f, err := os.Open(t.path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false, err
	}
	ino := inodeOf(st)
	rewritten := st.Size() == t.offset && !t.modTime.IsZero() && !st.ModTime().Equal(t.modTime)
	if st.Size() < t.offset || (t.inode != 0 && ino != t.inode) || rewritten || !t.continues(f) {
		t.offset, t.sig, t.partial, t.skip, reset = 0, nil, nil, false, true
	}
	t.inode = ino
	if st.Size() == t.offset && !reset {
		return false, nil
	}
	if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
		return reset, err
	}
	buf := make([]byte, 1<<20)
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			t.offset += int64(n)
			t.remember(buf[:n])
			data := buf[:n]
			for {
				i := bytes.IndexByte(data, '\n')
				if i < 0 {
					if !t.skip && len(t.partial)+len(data) <= maxLine {
						t.partial = append(t.partial, data...)
					} else {
						t.partial, t.skip = nil, true
					}
					break
				}
				line := data[:i]
				data = data[i+1:]
				if t.skip || len(t.partial)+len(line) > maxLine {
					t.partial, t.skip = nil, false
					continue
				}
				if len(t.partial) > 0 {
					line = append(t.partial, line...)
					t.partial = nil
				}
				if len(line) > 0 {
					fn(line)
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return reset, rerr
		}
	}
	// The time after reading: data appended while reading is then never mistaken for a
	// rewrite next time.
	if after, err := f.Stat(); err == nil {
		t.modTime = after.ModTime()
	}
	return reset, nil
}

// continues tells whether the file still holds, just before the cursor, the bytes read last
// time; a file truncated and rewritten in place fails this even when it has grown back.
func (t *tailFile) continues(f *os.File) bool {
	if len(t.sig) == 0 {
		return true
	}
	got := make([]byte, len(t.sig))
	if _, err := f.ReadAt(got, t.offset-int64(len(t.sig))); err != nil {
		return false
	}
	return bytes.Equal(got, t.sig)
}

// remember keeps the last sigLen bytes read.
func (t *tailFile) remember(b []byte) {
	if len(b) >= sigLen {
		t.sig = append(t.sig[:0], b[len(b)-sigLen:]...)
		return
	}
	t.sig = append(t.sig, b...)
	if len(t.sig) > sigLen {
		t.sig = append(t.sig[:0], t.sig[len(t.sig)-sigLen:]...)
	}
}

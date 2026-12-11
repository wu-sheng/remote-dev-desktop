package usage

import (
	"bytes"
	"io"
	"os"
	"time"
)

// maxLine bounds one JSONL record; longer lines (huge tool outputs) are skipped.
const maxLine = 64 << 20

// tailFile reads an append-only JSONL file incrementally: each call hands the complete
// lines added since the previous call to fn. It reports reset=true when the file shrank
// or was replaced, after which the caller must drop what it derived from the old content.
type tailFile struct {
	path    string
	offset  int64
	inode   uint64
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
	if st.Size() < t.offset || (t.inode != 0 && ino != t.inode) {
		t.offset, t.partial, t.skip, reset = 0, nil, false, true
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
				if len(t.partial) > 0 {
					line = append(t.partial, line...)
					t.partial = nil
				}
				if t.skip {
					t.skip = false
				} else if len(line) > 0 {
					fn(line)
				}
				data = data[i+1:]
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return reset, rerr
		}
	}
	t.modTime = st.ModTime()
	return reset, nil
}

package filegateway

import (
	"archive/zip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// view is a Transfer as the API returns it; directory only on the agent routes, shared_path
// only on the browser routes for a personal transfer that is active or completed.
type view struct {
	*record
	Files      []fileInfo `json:"files"`
	Directory  string     `json:"directory,omitempty"`
	SharedPath string     `json:"shared_path,omitempty"`
}

func (g *gateway) view(r *record, sc scope) (*view, error) {
	files, err := g.files(r)
	if err != nil {
		return nil, err
	}
	rc := *r // a copy, so the view can be encoded without g.mu
	v := &view{record: &rc, Files: files}
	if sc.agent {
		v.Directory = g.dirPath(r)
	} else if r.SessionID == "" && (r.Status == statusActive || r.Status == statusCompleted) {
		v.SharedPath = g.dirPath(r)
	}
	return v, nil
}

// writeView answers with the record. Callers hold g.mu.
func (g *gateway) writeView(w http.ResponseWriter, code int, r *record, sc scope) {
	v, err := g.view(r, sc)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "storage unavailable")
		return
	}
	writeJSON(w, code, v)
}

func (g *gateway) expired(r *record) bool { return g.now().UnixMilli() >= r.ExpiresAt }

// lookup finds a record the caller may see. Callers hold g.mu.
func (g *gateway) lookup(sc scope, id string) (*record, int, string) {
	r := g.recs[id]
	if !idRE.MatchString(id) || r == nil || (sc.agent && r.SessionID != sc.session) ||
		(!sc.agent && r.Status == statusStaging) {
		return nil, http.StatusNotFound, "transfer not found"
	}
	if g.expired(r) {
		return nil, http.StatusGone, "transfer expired"
	}
	return r, 0, ""
}

// locked runs fn with the caller's record under g.mu, or answers the lookup's error.
func (g *gateway) locked(w http.ResponseWriter, r *http.Request, sc scope, fn func(*record)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	rec, code, msg := g.lookup(sc, r.PathValue("id"))
	if rec == nil {
		writeErr(w, code, msg)
		return
	}
	fn(rec)
}

func (g *gateway) list(w http.ResponseWriter, _ *http.Request, sc scope) {
	g.mu.Lock()
	out := []*view{}
	for _, r := range g.recs {
		if g.expired(r) || (sc.agent && r.SessionID != sc.session) || (!sc.agent && r.Status == statusStaging) {
			continue
		}
		if v, err := g.view(r, sc); err == nil {
			out = append(out, v)
		}
	}
	g.mu.Unlock() // the views are copies; the response is written without the lock
	slices.SortFunc(out, func(a, b *view) int {
		if a.CreatedAt != b.CreatedAt {
			return int(b.CreatedAt - a.CreatedAt)
		}
		return strings.Compare(a.ID, b.ID)
	})
	writeJSON(w, http.StatusOK, map[string]any{"transfers": out})
}

func (g *gateway) create(w http.ResponseWriter, r *http.Request, sc scope) {
	var req agentCreateReq
	var ok bool
	if sc.agent {
		ok = decodeJSON(r, &req)
	} else {
		ok = decodeJSON(r, &req.createReq)
	}
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	rec, msg := g.newRecord(&req.createReq, sc, req.SessionTitle)
	if rec == nil {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	rec.ID = randHex(16)
	if err := g.makeDir(rec); err != nil {
		writeErr(w, http.StatusInternalServerError, "storage unavailable")
		return
	}
	if err := g.writeMeta(rec); err != nil {
		_ = g.removeDir(rec)
		writeErr(w, http.StatusInternalServerError, "storage unavailable")
		return
	}
	g.recs[rec.ID] = rec
	g.writeView(w, http.StatusCreated, rec, sc)
}

func (g *gateway) get(w http.ResponseWriter, r *http.Request, sc scope) {
	g.locked(w, r, sc, func(rec *record) { g.writeView(w, http.StatusOK, rec, sc) })
}

func (g *gateway) remove(w http.ResponseWriter, r *http.Request, sc scope) {
	g.locked(w, r, sc, func(rec *record) {
		if g.drop(rec) != nil {
			writeErr(w, http.StatusInternalServerError, "storage unavailable")
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
}

// uploadLimit is how many files a transfer may hold when receiving.
func (g *gateway) uploadLimit(r *record) int {
	if r.Kind == kindDownload {
		if r.MaxFiles > 0 {
			return r.MaxFiles
		}
		return g.lim.maxDownloadFiles
	}
	if r.MaxFiles > 0 {
		return min(r.MaxFiles, g.lim.maxUploadFiles)
	}
	return g.lim.maxUploadFiles
}

// canPut checks that the transfer takes this file now. Callers hold g.mu.
func (g *gateway) canPut(sc scope, r *record, name string) (int, string) {
	if sc.agent {
		if r.Kind != kindDownload || r.Status != statusStaging {
			return http.StatusConflict, "transfer does not take files"
		}
	} else {
		if r.Kind == kindDownload || r.Access == accessDownload {
			return http.StatusForbidden, "uploads are not allowed"
		}
		if r.Status != statusActive {
			return http.StatusConflict, "transfer does not take files"
		}
	}
	if !extAllowed(name, r.Extensions) {
		return http.StatusUnsupportedMediaType, "file type not allowed"
	}
	dir, err := g.safeDir(r)
	if err != nil {
		return http.StatusInternalServerError, "storage unavailable"
	}
	if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
		return http.StatusConflict, "file already exists"
	}
	files, err := g.files(r)
	if err != nil {
		return http.StatusInternalServerError, "storage unavailable"
	}
	if len(files) >= g.uploadLimit(r) {
		return http.StatusConflict, "file limit reached; send a single archive instead"
	}
	return 0, ""
}

// begin takes a data-transfer slot and marks the record busy, after check passes.
func (g *gateway) begin(w http.ResponseWriter, r *http.Request, sc scope, check func(*record) (int, string)) (*record, func()) {
	// Partial reads should not occupy the slots for uploads and streamed ZIPs.
	slots := g.sem
	if r.Method == http.MethodGet && r.PathValue("name") != "" && r.Header.Get("Range") != "" {
		slots = g.ranges
	}
	select {
	case slots <- struct{}{}:
	default:
		w.Header().Set("Retry-After", "1")
		writeErr(w, http.StatusTooManyRequests, "too many transfers in progress")
		return nil, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	rec, code, msg := g.lookup(sc, r.PathValue("id"))
	if rec != nil {
		code, msg = check(rec)
	}
	if code != 0 {
		<-slots
		writeErr(w, code, msg)
		return nil, nil
	}
	rec.busy++
	return rec, func() {
		g.mu.Lock()
		rec.busy--
		g.mu.Unlock()
		<-slots
	}
}

func (g *gateway) putFile(w http.ResponseWriter, r *http.Request, sc scope) {
	name := r.PathValue("name")
	if !validName(name) {
		writeErr(w, http.StatusBadRequest, "invalid file name")
		return
	}
	rec, done := g.begin(w, r, sc, func(rec *record) (int, string) { return g.canPut(sc, rec, name) })
	if rec == nil {
		return
	}
	defer done()
	n := r.ContentLength
	switch {
	case n < 0:
		writeErr(w, http.StatusLengthRequired, "content length required")
		return
	case n > g.lim.maxFileBytes:
		writeErr(w, http.StatusRequestEntityTooLarge, "file too large")
		return
	}
	// Free space less every upload still in flight (counted in full, even the part already
	// written, so the estimate errs on the safe side) must keep reserveBytes.
	g.mu.Lock()
	free, err := g.freeSpace(g.root)
	if err != nil || free-g.reserved-n < g.lim.reserveBytes {
		g.mu.Unlock()
		writeErr(w, http.StatusInsufficientStorage, "not enough free space")
		return
	}
	g.reserved += n
	rec.puts++
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.reserved -= n
		rec.puts--
		g.mu.Unlock()
	}()
	pname := randHex(16) + ".part"
	ppath := filepath.Join(g.root, "partial", pname)
	g.mu.Lock()
	g.partials[pname] = true
	g.mu.Unlock()
	defer func() {
		os.Remove(ppath)
		g.mu.Lock()
		delete(g.partials, pname)
		g.mu.Unlock()
	}()
	f, err := os.OpenFile(ppath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "storage unavailable")
		return
	}
	got, err := io.Copy(f, io.LimitReader(r.Body, n+1))
	if err == nil && got == n {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil || got != n {
		writeErr(w, http.StatusBadRequest, "upload incomplete or longer than its length")
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.recs[rec.ID] != rec || g.expired(rec) {
		writeErr(w, http.StatusNotFound, "transfer not found")
		return
	}
	if code, msg := g.canPut(sc, rec, name); code != 0 {
		writeErr(w, code, msg)
		return
	}
	dir, err := g.safeDir(rec)
	if err == nil {
		err = os.Link(ppath, filepath.Join(dir, name)) // never overwrites
		if err == nil {
			// Drop the partial name now, so the file has one link before it is listed.
			if rerr := os.Remove(ppath); rerr != nil {
				os.Remove(filepath.Join(dir, name))
				err = rerr
			}
		}
	}
	if err != nil {
		code, msg := http.StatusInternalServerError, "storage unavailable"
		if errors.Is(err, fs.ErrExist) {
			code, msg = http.StatusConflict, "file already exists"
		}
		writeErr(w, code, msg)
		return
	}
	g.writeView(w, http.StatusOK, rec, sc)
}

// personalBoth is a browser-created (Personal Inbox) upload the browser may read back.
func personalBoth(r *record) bool {
	return r.Kind == kindUpload && r.SessionID == "" && r.Access == accessBoth
}

// canRead checks that the browser may download from the transfer now. An agent's upload
// request is never readable here, whatever its record says.
func (g *gateway) canRead(r *record) (int, string) {
	if r.Access == accessUpload || (r.Kind == kindUpload && !personalBoth(r)) {
		return http.StatusForbidden, "downloads are not allowed"
	}
	if r.Status != statusActive && !(r.Status == statusCompleted && (r.Kind == kindDownload || personalBoth(r))) {
		return http.StatusConflict, "transfer is not available"
	}
	return 0, ""
}

func (g *gateway) getFile(w http.ResponseWriter, r *http.Request, sc scope) {
	name := r.PathValue("name")
	var dir string
	rec, done := g.begin(w, r, sc, func(rec *record) (int, string) {
		if code, msg := g.canRead(rec); code != 0 {
			return code, msg
		}
		var err error
		if dir, err = g.safeDir(rec); err != nil {
			return http.StatusInternalServerError, "storage unavailable"
		}
		if rec.Kind == kindDownload {
			if files, err := g.files(rec); err == nil && len(files) > g.lim.maxUploadFiles {
				return http.StatusConflict, "too many files; use the zip download"
			}
		}
		return 0, ""
	})
	if rec == nil {
		return
	}
	defer done()
	f, fi, err := openRegular(dir, name)
	if err != nil {
		writeErr(w, http.StatusNotFound, "file not found")
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", attachment(name))
	// Pin range requests to one file version, including replacements within
	// Last-Modified's one-second resolution. openRegular checked the stat type.
	st := fi.Sys().(*syscall.Stat_t)
	version := fmt.Sprintf("%d:%d:%d:%d:%v", st.Dev, st.Ino, fi.Size(), fi.ModTime().UnixNano(), st.Ctim)
	h.Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(version))))
	http.ServeContent(w, r, "", fi.ModTime(), f)
}

func (g *gateway) zip(w http.ResponseWriter, r *http.Request, sc scope) {
	names := r.URL.Query()["name"]
	for _, n := range names {
		if !validName(n) {
			writeErr(w, http.StatusBadRequest, "invalid file name")
			return
		}
	}
	var dir, title string
	rec, done := g.begin(w, r, sc, func(rec *record) (int, string) {
		if code, msg := g.canRead(rec); code != 0 {
			return code, msg
		}
		files, err := g.files(rec)
		if dir, err = g.safeDir(rec); err != nil || files == nil {
			return http.StatusInternalServerError, "storage unavailable"
		}
		have := make([]string, len(files))
		for i, f := range files {
			have[i] = f.Name
		}
		if len(names) == 0 {
			names = have
		} else {
			var uniq []string
			for _, n := range names {
				if !slices.Contains(have, n) {
					return http.StatusNotFound, "file not found"
				}
				if !slices.Contains(uniq, n) {
					uniq = append(uniq, n)
				}
			}
			names = uniq
		}
		if len(names) == 0 {
			return http.StatusNotFound, "no files"
		}
		title = rec.Title
		return 0, ""
	})
	if rec == nil {
		return
	}
	defer done()
	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", attachment(zipName(title)))
	zw := zip.NewWriter(w)
	for _, n := range names {
		f, fi, err := openRegular(dir, n)
		if err != nil {
			panic(http.ErrAbortHandler) // the archive is cut short rather than wrong
		}
		hw, err := zw.CreateHeader(&zip.FileHeader{Name: n, Method: zip.Store, Modified: fi.ModTime()})
		if err == nil {
			_, err = io.Copy(hw, f)
		}
		f.Close()
		if err != nil {
			panic(http.ErrAbortHandler)
		}
	}
	if zw.Close() != nil {
		panic(http.ErrAbortHandler)
	}
}

func (g *gateway) deleteFile(w http.ResponseWriter, r *http.Request, sc scope) {
	name := r.PathValue("name")
	if !validName(name) {
		writeErr(w, http.StatusBadRequest, "invalid file name")
		return
	}
	g.locked(w, r, sc, func(rec *record) {
		if rec.Kind == kindDownload || rec.Access == accessDownload {
			writeErr(w, http.StatusForbidden, "files cannot be removed here")
			return
		}
		if rec.Status != statusActive {
			writeErr(w, http.StatusConflict, "transfer is not active")
			return
		}
		dir, err := g.safeDir(rec)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "storage unavailable")
			return
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "storage unavailable")
			return
		}
		defer root.Close()
		if fi, err := root.Lstat(name); err != nil || !fi.Mode().IsRegular() {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		if root.Remove(name) != nil {
			writeErr(w, http.StatusInternalServerError, "storage unavailable")
			return
		}
		g.writeView(w, http.StatusOK, rec, sc)
	})
}

// countOK checks a finished upload request or snapshot against its file counts. An upload
// request above the per-request file limit is also met by one archive.
func (g *gateway) countOK(r *record, files []fileInfo) bool {
	n := len(files)
	lo := max(r.MinFiles, 1)
	if n >= lo && n <= g.uploadLimit(r) && (r.MaxFiles == 0 || n <= r.MaxFiles) {
		return true
	}
	return r.Kind == kindUpload && r.MaxFiles > g.lim.maxUploadFiles && n == 1 &&
		strings.HasSuffix(strings.ToLower(files[0].Name), ".zip")
}

func (g *gateway) complete(w http.ResponseWriter, r *http.Request, sc scope) {
	g.locked(w, r, sc, func(rec *record) {
		var next string
		freeze := false
		switch {
		case sc.agent && rec.Kind == kindDownload && rec.Status == statusStaging:
			next, freeze = statusActive, true
		case !sc.agent && rec.Kind == kindUpload && rec.Status == statusActive:
			next, freeze = statusCompleted, true
		case !sc.agent && rec.Kind == kindDownload && rec.Status == statusActive:
			next = statusCompleted
		default:
			writeErr(w, http.StatusConflict, "transfer cannot be completed")
			return
		}
		if rec.puts > 0 {
			writeErr(w, http.StatusConflict, "an upload is in progress")
			return
		}
		if freeze {
			files, err := g.files(rec)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "storage unavailable")
				return
			}
			if !g.countOK(rec, files) {
				writeErr(w, http.StatusConflict, "file count does not meet the request")
				return
			}
			if g.freeze(rec) != nil {
				writeErr(w, http.StatusInternalServerError, "storage unavailable")
				return
			}
		}
		g.setStatus(w, rec, next, sc)
	})
}

// setStatus persists a status change and answers with the record. Callers hold g.mu.
func (g *gateway) setStatus(w http.ResponseWriter, rec *record, next string, sc scope) {
	prev, published := rec.Status, rec.PublishedAt
	if rec.Kind == kindDownload && prev == statusStaging && next == statusActive {
		rec.PublishedAt = g.now().UnixMilli()
	}
	rec.Status = next
	if g.writeMeta(rec) != nil {
		rec.Status, rec.PublishedAt = prev, published
		writeErr(w, http.StatusInternalServerError, "storage unavailable")
		return
	}
	g.writeView(w, http.StatusOK, rec, sc)
}

func (g *gateway) unmount(w http.ResponseWriter, r *http.Request, sc scope) {
	g.locked(w, r, sc, func(rec *record) {
		if rec.Kind != kindMount || rec.Status != statusActive {
			writeErr(w, http.StatusConflict, "transfer is not an active mount")
			return
		}
		g.setStatus(w, rec, statusUnmounted, sc)
	})
}

// mount makes an unmounted mount active again under a new id; the old id never works again.
func (g *gateway) mount(w http.ResponseWriter, r *http.Request, sc scope) {
	g.locked(w, r, sc, func(rec *record) {
		if rec.Kind != kindMount || rec.Status != statusUnmounted || rec.busy > 0 {
			writeErr(w, http.StatusConflict, "transfer is not an unmounted mount")
			return
		}
		rec.Status = statusActive
		if g.rotate(rec) != nil {
			rec.Status = statusUnmounted
			writeErr(w, http.StatusInternalServerError, "storage unavailable")
			return
		}
		g.writeView(w, http.StatusOK, rec, sc)
	})
}

type event struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	Kind      string `json:"kind"`
	Status    string `json:"status"`
	CreatedAt int64  `json:"created_at"`
	Sensitive bool   `json:"sensitive"`
}

func (g *gateway) events(w http.ResponseWriter, _ *http.Request) {
	g.mu.Lock()
	out := []event{}
	for _, r := range g.recs {
		if r.SessionID != "" && !g.expired(r) && (r.Kind == kindUpload || r.Kind == kindDownload) &&
			(r.Status == statusActive || r.Status == statusCompleted) {
			out = append(out, event{r.ID, r.SessionID, r.Kind, r.Status, r.CreatedAt, r.Sensitive})
		}
	}
	g.mu.Unlock()
	slices.SortFunc(out, func(a, b event) int { return strings.Compare(a.ID, b.ID) })
	writeJSON(w, http.StatusOK, map[string]any{"events": out})
}

// attachment is a Content-Disposition that always downloads, with an ASCII fallback name.
func attachment(name string) string {
	var ascii, enc strings.Builder
	for _, c := range name {
		if c < 0x20 || c > 0x7e || c == '"' || c == '\\' || c == '%' {
			ascii.WriteByte('_')
		} else {
			ascii.WriteRune(c)
		}
	}
	for _, b := range []byte(name) {
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || strings.IndexByte("!#$&+-.^_`|~", b) >= 0 {
			enc.WriteByte(b)
		} else {
			fmt.Fprintf(&enc, "%%%02X", b)
		}
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii.String(), enc.String())
}

func zipName(title string) string {
	var b strings.Builder
	for _, c := range title {
		if b.Len() >= 80 {
			break
		}
		if validName(string(c)) && c != ' ' {
			b.WriteRune(c)
		} else {
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-.")
	if s == "" {
		s = "files"
	}
	return s + ".zip"
}

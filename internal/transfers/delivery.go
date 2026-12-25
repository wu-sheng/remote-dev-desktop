package transfers

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
)

// An attachment is handled by the browser or an external download manager.
// Observe bytes successfully streamed by the proxy, without buffering files,
// changing native links or letting a GET mark a transfer complete.
type streamWriter struct {
	http.ResponseWriter
	status  int
	written int64
	failed  bool
}

func (w *streamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *streamWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}
func (w *streamWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.written += int64(n)
	if err != nil || n != len(p) {
		w.failed = true
	}
	return n, err
}

// Receipts are short-lived hints. A restart or eviction leaves manual Done
// available. Transfer IDs identify immutable agent snapshots. Never keep paths.
type deliveries struct {
	mu    sync.Mutex
	items map[string]*receipt
}
type receipt struct {
	at    time.Time
	all   bool
	files map[[32]byte][]span
}
type span struct{ start, end int64 } // end exclusive
const maxReceipts = 256
const receiptTTL = 24 * time.Hour

func (d *deliveries) observe(r *http.Request, w *streamWriter, rt route) {
	if w.failed || r.Context().Err() != nil || (w.status != 200 && w.status != 206) {
		return
	}
	// The desktop can catch up on a later visit, so speculative fetches
	// must never count as a user receiving an attachment.
	for _, key := range []string{"Sec-Purpose", "Purpose", "X-Purpose", "X-Moz"} {
		purpose := strings.ToLower(r.Header.Get(key))
		if strings.Contains(purpose, "prefetch") || strings.Contains(purpose, "preview") || strings.Contains(purpose, "prerender") {
			return
		}
	}
	id, tail, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, WebPrefix+"/"), "/")
	var part span
	var names []string
	if length := w.Header().Get("Content-Length"); rt.file || length != "" {
		if size, err := strconv.ParseInt(length, 10, 64); err != nil || w.written != size {
			return
		}
	}
	if rt.file {
		names = []string{strings.TrimPrefix(tail, "files/")}
		if w.status == 206 {
			var last, total int64
			if n, err := fmt.Sscanf(w.Header().Get("Content-Range"), "bytes %d-%d/%d", &part.start, &last, &total); err != nil || n != 3 || part.start < 0 || last < part.start || last >= total || last-part.start+1 != w.written {
				return
			}
			part.end = last + 1
		}
	} else {
		if w.status != 200 || w.written == 0 {
			return
		}
		names = r.URL.Query()["name"]
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.items == nil {
		d.items = make(map[string]*receipt)
	}
	now := time.Now()
	rec := d.items[id]
	if rec == nil || now.Sub(rec.at) > receiptTTL {
		if len(d.items) >= maxReceipts {
			var oldest string
			for k, v := range d.items {
				if oldest == "" || v.at.Before(d.items[oldest].at) {
					oldest = k
				}
			}
			delete(d.items, oldest)
		}
		rec = &receipt{files: make(map[[32]byte][]span)}
		d.items[id] = rec
	}
	rec.at = now
	if len(names) == 0 {
		rec.all = true
		return
	}
	for _, name := range names {
		key := sha256.Sum256([]byte(name))
		ranges, ok := rec.files[key]
		if (ok && len(ranges) == 0) || (!ok && len(rec.files) >= maxUploadFile) {
			continue
		}
		// nil records a full file, including a zero-byte file or ZIP member.
		if part.end == 0 {
			rec.files[key] = nil
			continue
		}
		ranges = append(ranges, part)
		slices.SortFunc(ranges, func(a, b span) int { return cmp.Compare(a.start, b.start) })
		merged := ranges[:0]
		for _, s := range ranges {
			if n := len(merged); n > 0 && s.start <= merged[n-1].end {
				merged[n-1].end = max(merged[n-1].end, s.end)
			} else {
				merged = append(merged, s)
			}
		}
		rec.files[key] = merged[:min(len(merged), 64)]
	}
}

func (d *deliveries) served(t Transfer) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	rec := d.items[t.ID]
	if rec == nil || time.Since(rec.at) > receiptTTL || t.Kind != "download" || t.SessionID == "" || len(t.Files) == 0 {
		return false
	}
	if rec.all {
		return true
	}
	for _, f := range t.Files {
		ranges, ok := rec.files[sha256.Sum256([]byte(f.Name))]
		if !ok || len(ranges) > 0 && (ranges[0].start != 0 || ranges[0].end != f.Size) {
			return false
		}
	}
	return true
}

// Check the current snapshot on the gateway's public API. Never expose
// receipts for a deleted or expired transfer, or accept a client file list.
func (m *Module) delivery(w http.ResponseWriter, r *http.Request, path string) {
	w.Header().Set("Cache-Control", "no-store")
	// Most pending downloads have never been requested. Avoid querying the
	// gateway again for each of those on every toolbar refresh.
	id := strings.TrimPrefix(path, WebPrefix+"/")
	m.deliveries.mu.Lock()
	rec := m.deliveries.items[id]
	recent := rec != nil && time.Since(rec.at) <= receiptTTL
	m.deliveries.mu.Unlock()
	if !recent {
		platform.WriteJSON(w, http.StatusOK, map[string]bool{"served": false})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://files"+path, nil)
	if err != nil {
		http.Error(w, "invalid transfer", 400)
		return
	}
	resp, err := m.proxy.Transport.RoundTrip(req)
	if err != nil {
		m.proxyError(w, r, err)
		return
	}
	defer resp.Body.Close()
	var t Transfer
	served := resp.StatusCode == http.StatusOK &&
		json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&t) == nil &&
		path == WebPrefix+"/"+t.ID && m.deliveries.served(t)
	platform.WriteJSON(w, http.StatusOK, map[string]bool{"served": served})
}

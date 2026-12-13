package transfers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wu-sheng/remote-dev-desktop/internal/codeview"
)

// The file transfer MCP tools, served by `desktop-server mcp` beside code_view_link. Each call
// is made for the agent's own AoE session, found from the environment aoe gave it and checked
// against aoe's records (live and not archived) on every call; no tool takes a session, and no
// tool names a destination path: the files service keeps every transfer in a directory of its
// own. The tools report where received files are, never their contents.

// Instructions is what initialize adds about the file tools.
const Instructions = "The file tools move files between this machine and the user's browser through the remote " +
	"development desktop. file_request_upload asks the user for files, file_request_download offers files of this " +
	"session's checkouts for the user to download, file_mount makes a shared folder the user can open, and " +
	"file_request_status tells where received files are. Post the link a tool returns. Use them only when the user " +
	"asks to send or receive files."

// caller is what a tool needs of the agent calling it (codeview.MCPCaller).
type caller interface {
	Session() (codeview.Session, error)
	FileCheckout(codeview.Session, string) (codeview.Checkout, error)
	PublicURL() string
	Cwd() string
}

// ToolOptions configures the file tools.
type ToolOptions struct {
	Client *Client
}

type tools struct{ client *Client }

// downloadTimeout bounds file_request_download, which copies files.
const downloadTimeout = 30 * time.Minute

var (
	str  = map[string]any{"type": "string"}
	idIn = map[string]any{"type": "string", "pattern": idPattern.String(),
		"description": "The transfer's id, from the tool that made it or file_list."}
	ttlIn = map[string]any{"type": "integer", "minimum": 1, "maximum": maxNormalTTL,
		"description": "Optional: hours until the transfer expires, counted from its creation; at most 336, or 24 when sensitive."}
	sensitiveIn = map[string]any{"type": "boolean",
		"description": "Optional: the files are sensitive (credentials, personal data). Expires within 24 hours."}
	messageIn = map[string]any{"type": "string", "maxLength": 2000, "description": "Optional: a note shown to the user."}
	titleIn   = map[string]any{"type": "string", "maxLength": 200, "description": "A short title shown to the user."}
)

func schema(props map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

func tool(name, title, desc string, in map[string]any, ann map[string]any,
	fn func(t *tools, ctx context.Context, c caller, raw json.RawMessage) (string, error), t *tools) codeview.MCPTool {
	return codeview.MCPTool{Name: name, Title: title, Description: desc, InputSchema: in, Annotations: ann,
		Call: func(ctx context.Context, c *codeview.MCPCaller, raw json.RawMessage) (string, error) {
			return fn(t, ctx, c, raw)
		}}
}

// Tools returns the file transfer tools.
func Tools(o ToolOptions) []codeview.MCPTool {
	t := &tools{client: o.Client}
	readOnly := map[string]any{"readOnlyHint": true, "openWorldHint": false}
	changes := map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false, "openWorldHint": false}
	ends := map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false}
	out := []codeview.MCPTool{
		tool("file_mount", "Mount a shared folder",
			"Make a shared folder the user can open in the remote development desktop: a new, empty managed directory "+
				"on this machine that the user can upload to and download from (access), until it is unmounted or "+
				"expires. Returns its link and directory. With id only, mount an unmounted folder of this session again: "+
				"it gets a new id and link, and the old link never works again.",
			schema(map[string]any{
				"id": idIn, "title": titleIn, "message": messageIn, "sensitive": sensitiveIn, "ttl_hours": ttlIn,
				"access": map[string]any{"type": "string", "enum": []string{"upload", "download", "both"},
					"description": "Optional: what the user may do in the browser; both by default."},
			}), changes, (*tools).mount, t),
		tool("file_unmount", "Unmount a shared folder",
			"Unmount a shared folder of this session: the user's link stops working. The files stay until it expires; "+
				"file_mount with its id mounts it again under a new link.",
			schema(map[string]any{"id": idIn}, "id"), ends, (*tools).unmount, t),
		tool("file_list", "List file transfers",
			"List this AoE session's file transfers: shared folders, upload requests and downloads, with their ids, "+
				"links, status and files.",
			schema(map[string]any{}), readOnly, (*tools).list, t),
		tool("file_request_upload", "Ask the user for files",
			"Ask the user to upload files: returns a link to post. The user uploads between min_files (1 by default) "+
				"and max_files (50 by default) files, of the extensions given if any, and presses Complete. Then "+
				"file_request_status gives the directory and paths of the received files, read-only. The user can "+
				"upload at most 50 files one by one. A max_files above 50 needs .zip accepted (no extensions, or .zip "+
				"among them) and is met by one .zip archive instead, which is never extracted; the files themselves "+
				"stay capped at 50. A min_files above 50 (up to 200) can only be met by exactly one .zip archive, not "+
				"loose files; its file count is never checked.",
			schema(map[string]any{
				"title": titleIn, "message": messageIn, "sensitive": sensitiveIn, "ttl_hours": ttlIn,
				"min_files": map[string]any{"type": "integer", "minimum": 1, "maximum": maxUploadFile,
					"description": "Optional: the fewest files the user must upload; 1 by default, at most 200. " +
						"Above 50 the user must send exactly one .zip archive instead of loose files (the archive " +
						"is never extracted, so its file count is not checked), so .zip must be accepted; " +
						"max_files then defaults to min_files."},
				"max_files": map[string]any{"type": "integer", "minimum": 1, "maximum": maxUploadFile,
					"description": "Optional: the most files the user may upload; 50 by default, or min_files when " +
						"that is above 50. The user can upload at most 50 files one by one; above 50 (up to 200), " +
						"the request also accepts a single .zip archive in their place, so .zip must be accepted."},
				"extensions": map[string]any{"type": "array", "maxItems": 32, "items": str,
					"description": "Optional: the file extensions accepted, e.g. [\".csv\", \".txt\"]."},
			}, "title"), changes, (*tools).requestUpload, t),
		tool("file_request_download", "Offer files to download",
			"Offer files of this session's checkouts to the user: they are copied, as they are now, into a download "+
				"the user opens from the returned link and downloads one by one or as a zip, then presses Done. root is "+
				"the worktree or project directory (absolute, or relative to the current directory); files are regular "+
				"files in it (relative to root, or absolute), at most 200, with distinct names. Symlinks, special files "+
				"and Git's own data are refused.",
			schema(map[string]any{
				"title": titleIn, "message": messageIn, "sensitive": sensitiveIn, "ttl_hours": ttlIn,
				"root":  map[string]any{"type": "string", "description": "The worktree or project directory the files are in."},
				"files": map[string]any{"type": "array", "minItems": 1, "maxItems": maxUploadFile, "items": str},
			}, "title", "root", "files"), changes, (*tools).requestDownload, t),
		tool("file_request_status", "File transfer status",
			"The status of one of this session's transfers: whether the user completed it, and the directory and paths "+
				"of its files on this machine (read them from there). Contents are never returned.",
			schema(map[string]any{"id": idIn}, "id"), readOnly, (*tools).status, t),
		tool("file_request_cancel", "Cancel a file transfer",
			"Cancel one of this session's transfers: its link stops working and its files are deleted.",
			schema(map[string]any{"id": idIn}, "id"), ends, (*tools).cancel, t),
		tool("file_link", "File transfer link",
			"The desktop link of one of this session's transfers, to post for the user.",
			schema(map[string]any{"id": idIn}, "id"), readOnly, (*tools).link, t),
	}
	for i := range out {
		if out[i].Name == "file_request_download" {
			out[i].Timeout = downloadTimeout
		}
	}
	return out
}

// decode reads a tool's arguments strictly: an argument it does not take, such as a session or
// a destination path, is an error rather than ignored.
func decode(raw json.RawMessage, v any, shape string) error {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		raw = json.RawMessage("{}")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		if strings.Contains(err.Error(), "unknown field") {
			return fmt.Errorf("arguments must be %s (%v); the AoE session is always this agent's own", shape, err)
		}
		return fmt.Errorf("arguments must be %s", shape)
	}
	return nil
}

// meta are the arguments every new transfer takes.
type meta struct {
	Title     string `json:"title"`
	Message   string `json:"message"`
	Sensitive bool   `json:"sensitive"`
	TTLHours  int    `json:"ttl_hours"`
}

func (m meta) create(kind, access string, sess codeview.Session) (Create, error) {
	title := strings.TrimSpace(m.Title)
	if title == "" {
		title = strings.TrimSpace(sess.Title)
	}
	if title == "" || utf8.RuneCountInString(title) > 200 || !printable(title, false) {
		return Create{}, errors.New("title is required: a short line of text, at most 200 characters")
	}
	msg := strings.TrimSpace(m.Message)
	if utf8.RuneCountInString(msg) > 2000 || !printable(msg, true) {
		return Create{}, errors.New("message must be text of at most 2000 characters")
	}
	max := maxNormalTTL
	if m.Sensitive {
		max = maxSecretTTL
	}
	if m.TTLHours < 0 || m.TTLHours > max {
		if m.Sensitive {
			return Create{}, fmt.Errorf("ttl_hours %d: a sensitive transfer expires within %d hours", m.TTLHours, maxSecretTTL)
		}
		return Create{}, fmt.Errorf("ttl_hours %d: use 1 to %d hours", m.TTLHours, maxNormalTTL)
	}
	return Create{Title: title, Kind: kind, Access: access, Sensitive: m.Sensitive, Message: msg, TTLHours: m.TTLHours,
		SessionTitle: clean(sess.Title)}, nil
}

func printable(s string, lines bool) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if lines && (r == '\n' || r == '\t') {
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

func (t *tools) mount(ctx context.Context, c caller, raw json.RawMessage) (string, error) {
	var a struct {
		ID     string `json:"id"`
		Access string `json:"access"`
		meta
	}
	if err := decode(raw, &a, "{id} or {title, access?, message?, sensitive?, ttl_hours?}"); err != nil {
		return "", err
	}
	sess, err := c.Session()
	if err != nil {
		return "", err
	}
	if a.ID != "" {
		if a.Title != "" || a.Access != "" || a.Message != "" || a.Sensitive || a.TTLHours != 0 {
			return "", errors.New("give id alone to mount a folder again, or no id for a new folder")
		}
		id, err := checkID(a.ID)
		if err != nil {
			return "", err
		}
		old, err := t.own(ctx, sess, id)
		if err != nil {
			return "", err
		}
		if old.Kind != "mount" {
			return "", fmt.Errorf("transfer %s is not a shared folder", id)
		}
		tr, err := t.client.Mount(ctx, sess.ID, id)
		if err != nil {
			return "", t.failure(err, "nothing was mounted")
		}
		if err := mine(tr, sess); err != nil {
			return "", err
		}
		return report(tr, c.PublicURL(), "Mounted again under a new id and link; the old link no longer works. Post the new link for the user.")
	}
	access := a.Access
	if access == "" {
		access = "both"
	}
	if access != "upload" && access != "download" && access != "both" {
		return "", fmt.Errorf("access %q: use upload, download or both", clean(access))
	}
	cr, err := a.meta.create("mount", access, sess)
	if err != nil {
		return "", err
	}
	tr, err := t.client.Create(ctx, sess.ID, cr)
	if err != nil {
		return "", t.failure(err, "nothing was mounted")
	}
	if err := mine(tr, sess); err != nil {
		return "", err
	}
	return report(tr, c.PublicURL(), "Shared folder mounted. Files placed in directory are offered to the user; files the "+
		"user uploads appear there. Post the link for the user.")
}

func (t *tools) unmount(ctx context.Context, c caller, raw json.RawMessage) (string, error) {
	sess, id, err := idCall(c, raw)
	if err != nil {
		return "", err
	}
	if _, err := t.own(ctx, sess, id); err != nil {
		return "", err
	}
	tr, err := t.client.Unmount(ctx, sess.ID, id)
	if err != nil {
		return "", t.failure(err, "nothing was unmounted")
	}
	return report(tr, c.PublicURL(), "Unmounted: the link no longer works. file_mount with this id mounts it again under a new link.")
}

func (t *tools) list(ctx context.Context, c caller, raw json.RawMessage) (string, error) {
	var a struct{}
	if err := decode(raw, &a, "{} (no arguments)"); err != nil {
		return "", err
	}
	sess, err := c.Session()
	if err != nil {
		return "", err
	}
	ts, err := t.client.List(ctx, sess.ID)
	if err != nil {
		return "", t.failure(err, "the transfers cannot be listed")
	}
	views := []map[string]any{}
	for _, tr := range ts {
		if tr.SessionID != "" && tr.SessionID != sess.ID {
			continue
		}
		views = append(views, view(tr, c.PublicURL()))
	}
	return marshal(map[string]any{"session": sess.Title, "transfers": views})
}

func (t *tools) requestUpload(ctx context.Context, c caller, raw json.RawMessage) (string, error) {
	var a struct {
		meta
		MinFiles   int      `json:"min_files"`
		MaxFiles   int      `json:"max_files"`
		Extensions []string `json:"extensions"`
	}
	if err := decode(raw, &a, "{title, message?, min_files?, max_files?, extensions?, sensitive?, ttl_hours?}"); err != nil {
		return "", err
	}
	sess, err := c.Session()
	if err != nil {
		return "", err
	}
	// An agent's upload request is always upload-only; the gateway refuses anything else.
	cr, err := a.meta.create("upload", "upload", sess)
	if err != nil {
		return "", err
	}
	if a.MinFiles < 0 || a.MinFiles > maxUploadFile {
		return "", fmt.Errorf("min_files %d: use 1 to %d", a.MinFiles, maxUploadFile)
	}
	if a.MaxFiles < 0 || a.MaxFiles > maxUploadFile {
		return "", fmt.Errorf("max_files %d: use 1 to %d", a.MaxFiles, maxUploadFile)
	}
	lo, hi := a.MinFiles, a.MaxFiles
	if lo == 0 {
		lo = 1
	}
	if hi == 0 {
		// As the gateway does: an omitted max_files is 50, or min_files when that is larger.
		hi = max(maxFilesEach, lo)
	}
	if lo > hi {
		return "", fmt.Errorf("min_files %d is more than max_files %d", lo, hi)
	}
	cr.MinFiles, cr.MaxFiles = a.MinFiles, a.MaxFiles
	if cr.Extensions, err = extensions(a.Extensions); err != nil {
		return "", err
	}
	if lo > maxFilesEach && len(cr.Extensions) > 0 && !slices.Contains(cr.Extensions, ".zip") {
		return "", fmt.Errorf("min_files %d: above %d the user must send exactly one .zip archive, not loose files, "+
			"so add .zip to extensions (or give none), or ask for at most %d files", lo, maxFilesEach, maxFilesEach)
	}
	if hi > maxFilesEach && len(cr.Extensions) > 0 && !slices.Contains(cr.Extensions, ".zip") {
		return "", fmt.Errorf("max_files %d: above %d the user sends one .zip archive instead, so add .zip to extensions "+
			"(or give none), or ask for at most %d files", hi, maxFilesEach, maxFilesEach)
	}
	tr, err := t.client.Create(ctx, sess.ID, cr)
	if err != nil {
		return "", t.failure(err, "nothing was requested")
	}
	if err := mine(tr, sess); err != nil {
		return "", err
	}
	note := "Upload requested. Post the link for the user; once they press Complete, file_request_status gives the " +
		"received files' paths (read-only)."
	if lo > maxFilesEach {
		note += fmt.Sprintf(" min_files is above %d, more than the user can upload one by one, so the request can "+
			"only be met by exactly one .zip archive, not loose files. Ask the user to send one .zip; it is never "+
			"extracted, so the number of files inside it is not checked.", maxFilesEach)
	} else if hi > maxFilesEach {
		note += fmt.Sprintf(" The user can upload at most %d files one by one; for more, ask them to send one .zip "+
			"archive in their place, which counts as the whole upload and is never extracted.", maxFilesEach)
	}
	return report(tr, c.PublicURL(), note)
}

// maxFilesEach is how many files the user can upload one by one to a request (the gateway's
// per-request file limit). A request with a larger max_files is also met by one .zip archive.
const maxFilesEach = 50

var extPattern = regexp.MustCompile(`^\.[a-z0-9]{1,16}(\.[a-z0-9]{1,16})?$`)

func extensions(in []string) ([]string, error) {
	if len(in) > 32 {
		return nil, errors.New("extensions: at most 32")
	}
	var out []string
	seen := map[string]bool{}
	for _, e := range in {
		e = strings.ToLower(strings.TrimSpace(e))
		if e != "" && !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		if !extPattern.MatchString(e) {
			return nil, fmt.Errorf("extension %q: use a dot and letters or digits, e.g. .csv", clean(e))
		}
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	return out, nil
}

// source is a file of a download, open and checked.
type source struct {
	name string
	f    *os.File
	size int64
}

func (t *tools) requestDownload(ctx context.Context, c caller, raw json.RawMessage) (string, error) {
	var a struct {
		meta
		Root  string   `json:"root"`
		Files []string `json:"files"`
	}
	if err := decode(raw, &a, "{title, root, files, message?, sensitive?, ttl_hours?}"); err != nil {
		return "", err
	}
	sess, err := c.Session()
	if err != nil {
		return "", err
	}
	cr, err := a.meta.create("download", "download", sess)
	if err != nil {
		return "", err
	}
	if len(a.Files) == 0 || len(a.Files) > maxUploadFile {
		return "", fmt.Errorf("files: give 1 to %d files", maxUploadFile)
	}
	co, err := c.FileCheckout(sess, a.Root)
	if err != nil {
		return "", err
	}
	srcs, err := openSources(co.Path, strings.TrimSpace(a.Root), c.Cwd(), a.Files)
	if err != nil {
		return "", err
	}
	defer func() {
		for _, s := range srcs {
			s.f.Close()
		}
	}()
	tr, err := t.client.Create(ctx, sess.ID, cr)
	if err != nil {
		return "", t.failure(err, "nothing was offered")
	}
	abort := func(why error) (string, error) {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTimeout)
		defer cancel()
		if cerr := t.client.Cancel(cctx, sess.ID, tr.ID); cerr != nil && !errors.Is(cerr, ErrNotFound) {
			return "", fmt.Errorf("%v; removing the unfinished download failed too (%v): cancel it with file_request_cancel(id %q)",
				why, cerr, tr.ID)
		}
		return "", fmt.Errorf("%v; nothing was offered", why)
	}
	if err := mine(tr, sess); err != nil {
		return abort(err)
	}
	if tr.Status != "staging" || tr.Kind != "download" {
		return abort(fmt.Errorf("the file transfer service made a %s download in state %s, not a staged one", clean(tr.Kind), clean(tr.Status)))
	}
	for _, s := range srcs {
		got, err := t.client.PutFile(ctx, sess.ID, tr.ID, s.name, io.LimitReader(s.f, s.size), s.size)
		if err != nil {
			return abort(fmt.Errorf("copying %s: %v", s.name, t.failure(err, "")))
		}
		if !hasFile(got, s.name, s.size) {
			return abort(fmt.Errorf("copying %s: the file changed while it was copied, or was not kept whole", s.name))
		}
	}
	done, err := t.client.Complete(ctx, sess.ID, tr.ID)
	if err != nil {
		return abort(t.failure(err, ""))
	}
	if err := mine(done, sess); err != nil {
		return abort(err)
	}
	return report(done, c.PublicURL(), "Download offered. Post the link for the user; file_request_status tells when they press Done.")
}

func hasFile(tr Transfer, name string, size int64) bool {
	for _, f := range tr.Files {
		if f.Name == name {
			return f.Size == size
		}
	}
	return false
}

// openSources opens each file for a download: a regular file inside the checkout top,
// relative to root (itself relative to cwd) or absolute, reached without a symlink below top
// and outside Git's own data. Names must be distinct.
func openSources(top, root, cwd string, files []string) (out []source, err error) {
	defer func() {
		if err != nil {
			for _, s := range out {
				s.f.Close()
			}
			out = nil
		}
	}()
	base := root
	if !filepath.IsAbs(base) {
		base = filepath.Join(cwd, base)
	}
	if real, rerr := filepath.EvalSymlinks(base); rerr == nil {
		base = real
	}
	if !within(base, top) {
		return nil, fmt.Errorf("root %q is not inside its checkout", root)
	}
	r, err := os.OpenRoot(top)
	if err != nil {
		return nil, fmt.Errorf("root %q cannot be opened", root)
	}
	defer r.Close()
	names := map[string]string{}
	for _, f := range files {
		f = strings.TrimSpace(f)
		if f == "" || strings.IndexByte(f, 0) >= 0 {
			return out, errors.New("files: an empty or invalid path")
		}
		p := f
		if !filepath.IsAbs(p) {
			p = filepath.Join(base, p)
		}
		p = filepath.Clean(p)
		if !within(p, top) || p == top {
			return out, fmt.Errorf("%s is not a file inside %s", clean(f), top)
		}
		rel, _ := filepath.Rel(top, p)
		s, err := openSource(r, rel)
		if err != nil {
			return out, fmt.Errorf("%s: %v", clean(f), err)
		}
		if prev, dup := names[s.name]; dup {
			s.f.Close()
			return out, fmt.Errorf("%s and %s have the same name, %s; a download holds one file of a name", clean(prev), clean(f), s.name)
		}
		names[s.name] = f
		out = append(out, s)
	}
	return out, nil
}

func openSource(r *os.Root, rel string) (source, error) {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	name := parts[len(parts)-1]
	if !validName(name) {
		return source{}, errors.New("the file's name cannot be offered")
	}
	for i, p := range parts {
		if p == "" || p == "." || p == ".." {
			return source{}, errors.New("not a plain path")
		}
		if strings.EqualFold(p, ".git") {
			return source{}, errors.New("Git's own data is never offered")
		}
		fi, err := r.Lstat(filepath.Join(parts[:i+1]...))
		if err != nil {
			return source{}, errors.New("no such file")
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return source{}, errors.New("a symlink is never followed; give the file it points to")
		}
		if i < len(parts)-1 && !fi.IsDir() {
			return source{}, errors.New("no such file")
		}
		if i == len(parts)-1 && !fi.Mode().IsRegular() {
			return source{}, errors.New("not a regular file (directories, devices, FIFOs and sockets are refused)")
		}
		if i == len(parts)-1 && !singleLink(fi) {
			return source{}, errors.New("a file with hard links is refused: its other names may be outside the checkout")
		}
	}
	before, _ := r.Lstat(rel)
	f, err := r.OpenFile(rel, openFlags, 0)
	if err != nil {
		return source{}, errors.New("cannot be read")
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || before == nil || !os.SameFile(before, fi) {
		f.Close()
		return source{}, errors.New("changed while it was opened")
	}
	if !singleLink(fi) {
		f.Close()
		return source{}, errors.New("a file with hard links is refused: its other names may be outside the checkout")
	}
	return source{name: name, f: f, size: fi.Size()}, nil
}

// singleLink reports whether fi is a regular file with exactly one link, as the file gateway
// checks its own files. A hard link in a checkout can name a file anywhere on the filesystem
// (a key, another user's checkout), so a file with more than one name is never offered. The
// link count is read from the platform's stat structure by field name, so this compiles
// everywhere; where the platform reports none, the file is refused.
func singleLink(fi os.FileInfo) bool {
	if !fi.Mode().IsRegular() {
		return false
	}
	v := reflect.ValueOf(fi.Sys())
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return false
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return false
	}
	n := v.FieldByName("Nlink")
	switch {
	case !n.IsValid():
		return false
	case n.CanUint():
		return n.Uint() == 1
	case n.CanInt():
		return n.Int() == 1
	}
	return false
}

func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}

func (t *tools) status(ctx context.Context, c caller, raw json.RawMessage) (string, error) {
	sess, id, err := idCall(c, raw)
	if err != nil {
		return "", err
	}
	tr, err := t.own(ctx, sess, id)
	if err != nil {
		return "", err
	}
	return marshal(view(tr, c.PublicURL()))
}

func (t *tools) cancel(ctx context.Context, c caller, raw json.RawMessage) (string, error) {
	sess, id, err := idCall(c, raw)
	if err != nil {
		return "", err
	}
	if _, err := t.own(ctx, sess, id); err != nil {
		return "", err
	}
	if err := t.client.Cancel(ctx, sess.ID, id); err != nil {
		if errors.Is(err, ErrNotFound) {
			return fmt.Sprintf("Transfer %s is already gone.", id), nil
		}
		return "", t.failure(err, "nothing was cancelled")
	}
	return fmt.Sprintf("Cancelled transfer %s: its link no longer works and its files are deleted.", id), nil
}

func (t *tools) link(ctx context.Context, c caller, raw json.RawMessage) (string, error) {
	sess, id, err := idCall(c, raw)
	if err != nil {
		return "", err
	}
	tr, err := t.own(ctx, sess, id)
	if err != nil {
		return "", err
	}
	if tr.Status == "staging" {
		return "", fmt.Errorf("transfer %s is still being prepared and has no link yet", id)
	}
	return desktopLink(c.PublicURL(), tr.ID), nil
}

// idCall decodes {id} and finds the caller's session.
func idCall(c caller, raw json.RawMessage) (codeview.Session, string, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := decode(raw, &a, "{id}"); err != nil {
		return codeview.Session{}, "", err
	}
	sess, err := c.Session()
	if err != nil {
		return codeview.Session{}, "", err
	}
	id, err := checkID(a.ID)
	return sess, id, err
}

func checkID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if !validID(id) {
		return "", fmt.Errorf("id %q is not a transfer id: use the id a file tool or file_list gave", clean(id))
	}
	return id, nil
}

// own reads one of the session's transfers; the service scopes it by the session header, and
// a transfer it says belongs to another session is refused all the same.
func (t *tools) own(ctx context.Context, sess codeview.Session, id string) (Transfer, error) {
	tr, err := t.client.Get(ctx, sess.ID, id)
	if errors.Is(err, ErrNotFound) {
		return Transfer{}, fmt.Errorf("this AoE session has no transfer %s; file_list shows its transfers", id)
	}
	if err != nil {
		return Transfer{}, t.failure(err, "")
	}
	if err := mine(tr, sess); err != nil {
		return Transfer{}, err
	}
	return tr, nil
}

func mine(tr Transfer, sess codeview.Session) error {
	if tr.SessionID != "" && tr.SessionID != sess.ID {
		return errors.New("the file transfer service answered with another session's transfer")
	}
	return nil
}

func (t *tools) failure(err error, after string) error {
	var se *ServiceError
	var msg string
	switch {
	case errors.Is(err, ErrOffline):
		msg = "the file transfer service is not running; ask the user to start it"
	case errors.As(err, &se):
		msg = se.Error()
	case errors.Is(err, ErrNotFound):
		msg = "the file transfer service has no such transfer for this session"
	default:
		msg = err.Error()
	}
	if after != "" {
		msg += "; " + after
	}
	return errors.New(msg)
}

func desktopLink(public, id string) string { return public + "/desktop?transfer=" + id }

// view is a transfer as the tools report it: no contents, and the paths of its files only
// inside its own directory.
func view(tr Transfer, public string) map[string]any {
	v := map[string]any{
		"id": tr.ID, "title": clean(tr.Title), "kind": tr.Kind, "access": tr.Access, "sensitive": tr.Sensitive,
		"status": tr.Status, "created_at": ms(tr.CreatedAt), "expires_at": ms(tr.ExpiresAt),
	}
	if tr.Status != "staging" && validID(tr.ID) {
		v["link"] = desktopLink(public, tr.ID)
	}
	if tr.Message != "" {
		v["message"] = clean(tr.Message)
	}
	if tr.MinFiles > 0 {
		v["min_files"] = tr.MinFiles
	}
	if tr.MaxFiles > 0 {
		v["max_files"] = tr.MaxFiles
	}
	if len(tr.Extensions) > 0 {
		v["extensions"] = tr.Extensions
	}
	dir := ""
	if d := filepath.Clean(tr.Directory); tr.Directory != "" && filepath.IsAbs(d) && printable(d, false) {
		dir = d
		v["directory"] = d
	}
	files := []map[string]any{}
	for _, f := range tr.Files {
		if !validName(f.Name) {
			continue
		}
		e := map[string]any{"name": f.Name, "size": f.Size}
		if dir != "" {
			e["path"] = filepath.Join(dir, f.Name)
		}
		files = append(files, e)
	}
	v["files"] = files
	return v
}

func ms(t int64) string {
	if t <= 0 {
		return ""
	}
	return time.UnixMilli(t).UTC().Format(time.RFC3339)
}

func report(tr Transfer, public, note string) (string, error) {
	v := view(tr, public)
	v["note"] = note
	return marshal(v)
}

func marshal(v any) (string, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

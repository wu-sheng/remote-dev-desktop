package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"
)

const (
	cleanupTimeout   = 2 * time.Minute
	maxCleanupBody   = 64 << 10
	maxCleanupFields = 64
	// maxCount is the largest count printed: every reader of the JSON holds it exactly.
	maxCount = 1<<53 - 1
)

var (
	// metricName is the only shape of a count's name that cleanup accepts.
	metricName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	// countText is a nonnegative JSON integer: no sign, fraction, exponent or leading zero.
	countText = regexp.MustCompile(`^(0|[1-9][0-9]{0,15})$`)
)

// runCleanup posts /control/cleanup (with ?dry_run=1 for --dry-run) to the gateway on the
// socket. The gateway cleans its own storage root, so the socket alone names what is cleaned.
// On success it prints one JSON object of the gateway's counts, with "dry_run":1 added for
// --dry-run, and exits 0. The gateway's answer must be one JSON object whose fields are all
// nonnegative integers with plain names, each once; anything else is refused whole and nothing
// is printed on stdout. Errors are reported by kind, never with the gateway's text, so no file
// name, path or title can reach the output or a log.
func runCleanup(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("file-gateway cleanup", flag.ContinueOnError)
	fl.SetOutput(stderr)
	dryRun := fl.Bool("dry-run", false, "count what would be removed, remove nothing")
	socket := fl.String("socket", defaultSocket(), "the running gateway's Unix socket; that gateway cleans its own storage root")
	fl.Usage = func() { fmt.Fprint(stderr, usageText, "\nFlags:\n"); fl.PrintDefaults() }
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if fl.NArg() > 0 {
		fl.Usage()
		return 2
	}
	if !filepath.IsAbs(*socket) {
		fmt.Fprintln(stderr, "file-gateway cleanup: --socket must be an absolute path")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	counts, err := postCleanup(ctx, filepath.Clean(*socket), *dryRun)
	if err != nil {
		fmt.Fprintln(stderr, "file-gateway cleanup:", err)
		return 1
	}
	if *dryRun {
		counts["dry_run"] = 1
	}
	out, err := json.Marshal(counts) // a map's keys are written sorted
	if err != nil {
		fmt.Fprintln(stderr, "file-gateway cleanup: cannot write the counts")
		return 1
	}
	_, _ = stdout.Write(append(out, '\n'))
	return 0
}

// cleanupError is an error whose text is ours alone.
type cleanupError string

func (e cleanupError) Error() string { return string(e) }

func postCleanup(ctx context.Context, socket string, dryRun bool) (map[string]uint64, error) {
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
		Proxy:             nil,
	}}
	u := "http://file-gateway/control/cleanup"
	if dryRun {
		u += "?dry_run=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return nil, cleanupError("cannot build the request")
	}
	req.Header.Set("X-Desk-Request", "1")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, dialError(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxCleanupBody))
		return nil, cleanupError("the gateway answered HTTP " + strconv.Itoa(resp.StatusCode))
	}
	if mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return nil, cleanupError("the gateway's answer is not JSON")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCleanupBody+1))
	if err != nil {
		return nil, cleanupError("cannot read the gateway's answer")
	}
	if len(body) > maxCleanupBody {
		return nil, cleanupError("the gateway's answer is too large")
	}
	return parseCounts(body, dryRun)
}

// dialError names why the gateway could not be reached, without the system's message.
func dialError(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return cleanupError("the gateway did not answer in time")
	case errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.ECONNREFUSED):
		return cleanupError("the gateway is not running on its socket")
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return cleanupError("no permission to reach the gateway's socket")
	default:
		return cleanupError("cannot reach the gateway")
	}
}

var errBadAnswer = cleanupError("the gateway's answer is not an object of counts")

// parseCounts reads one JSON object of counts: every field a nonnegative integer up to
// maxCount with a plain lowercase name, no name twice, at most maxCleanupFields fields, and
// nothing after the object. A "dry_run" field, if the gateway sends one, must agree with the
// request (1 for a dry run, 0 otherwise) and is not counted. Anything else refuses the whole
// answer.
func parseCounts(body []byte, dryRun bool) (map[string]uint64, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errBadAnswer
	}
	counts := map[string]uint64{}
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, errBadAnswer
		}
		name, ok := t.(string)
		if !ok || !metricName.MatchString(name) || seen[name] {
			return nil, errBadAnswer
		}
		seen[name] = true
		if len(seen) > maxCleanupFields {
			return nil, errBadAnswer
		}
		t, err = dec.Token()
		if err != nil {
			return nil, errBadAnswer
		}
		num, ok := t.(json.Number)
		if !ok || !countText.MatchString(string(num)) {
			return nil, errBadAnswer
		}
		n, err := strconv.ParseUint(string(num), 10, 64)
		if err != nil || n > maxCount {
			return nil, errBadAnswer
		}
		if name == "dry_run" {
			if (n == 1) != dryRun || n > 1 {
				return nil, errBadAnswer
			}
			continue
		}
		counts[name] = n
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, errBadAnswer
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errBadAnswer
	}
	return counts, nil
}

package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/wu-sheng/remote-dev-desktop/internal/memory"
)

// The desktop's Memory view reads through its own client. Run that client against this service,
// so a change of the tools, the scope rules or the version ids shows here.
func TestDesktopClientReadsThisService(t *testing.T) {
	dir, err := os.MkdirTemp("", "mem") // a socket path must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	docs := map[string]string{
		"knowledge/global/review.md":   "<!-- memory {\"tasks\":[\"review\"]} -->\n# Review\n",
		"knowledge/org/api/queue.md":   "# Queue\nOne writer. ünïcode\n",
		"knowledge/org/other/queue.md": "# Other\n",
	}
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: &service{docs: docs, revision: "r1", slots: make(chan struct{}, 1)}}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	c, ctx := memory.NewClient(filepath.Join(dir, "s")), context.Background()

	cat, err := c.Catalog(ctx, memory.Scope{Repo: "org/api", Task: "review"})
	if err != nil || cat.Revision != "r1" || !slices.Equal(cat.Documents, []string{"knowledge/global/review.md", "knowledge/org/api/queue.md"}) {
		t.Fatalf("%+v %v", cat, err)
	}
	if cat, err = c.Catalog(ctx, memory.Scope{Repo: "org/api", Task: "merge"}); err != nil || len(cat.Documents) != 1 {
		t.Errorf("the task did not narrow the catalog: %+v %v", cat, err)
	}
	for _, p := range cat.Documents {
		r, err := c.Read(ctx, p)
		if err != nil || r.Text != docs[p] || r.Version != cat.Versions[p] {
			t.Errorf("%s: %+v %v, want version %s", p, r, err, cat.Versions[p])
		}
	}
	var refused *memory.ToolError
	if _, err := c.Read(ctx, "knowledge/org/api/none.md"); !errors.As(err, &refused) || refused.Message != "unknown document" {
		t.Errorf("an unknown record: %v", err)
	}
	if got, err := c.Search(ctx, "queue", memory.Scope{Repo: "nobody/none", Task: "none"}); err != nil && !errors.As(err, &refused) || len(got) != 0 {
		t.Errorf("a search without records in scope: %v %v", got, err)
	}
}

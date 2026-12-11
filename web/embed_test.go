package web

import (
	"bytes"
	"strings"
	"testing"
)

func TestRenderNamesTheOwner(t *testing.T) {
	for _, page := range [][]byte{Desktop, Login, CodeView} {
		if !bytes.Contains(page, []byte(ownerMark)) {
			t.Fatal("a page has no place for the owner's name")
		}
		got := string(Render(page, "Sheng"))
		if !strings.Contains(got, "Sheng&#39;s Remote") || strings.Contains(got, ownerMark) {
			t.Errorf("with an owner: %.300q", got)
		}
		got = string(Render(page, " "))
		if strings.Contains(got, "&#39;s") || strings.Contains(got, ownerMark) || !strings.Contains(got, "Remote") {
			t.Errorf("without an owner: %.300q", got)
		}
	}
	if got := string(Render([]byte("<title>"+ownerMark+"x</title>"), `<b>"A&B"</b>`)); got != "<title>&lt;b&gt;&#34;A&amp;B&#34;&lt;/b&gt;&#39;s x</title>" {
		t.Errorf("escaped = %q", got)
	}
}

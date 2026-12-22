package web

import (
	"bytes"
	"testing"
)

func TestBrowserPageEmbedsSessionGroups(t *testing.T) {
	if bytes.Contains(Browser, []byte(scriptMark)) || !bytes.Contains(Browser, DesktopScript) {
		t.Fatal("manual browser access needs the shared AoE session menu")
	}
}

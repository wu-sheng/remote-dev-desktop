// Package memorychange describes one knowledge edit shown to a human for review.
// It carries neither an approval nor any capability to write.
package memorychange

import (
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"
)

type Edit struct {
	Action string `json:"action"`
	Path   string `json:"path"`
	Text   string `json:"text"`
	Base   string `json:"base"`
}

// Retired identifies old, already published placeholder records.
const Retired = "# Retired\n\nRemoved from active guidance by the maintainer. See the backup history for prior versions.\n"

var knowledge = regexp.MustCompile(`^knowledge/(global|[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}/[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99})/[a-zA-Z0-9][a-zA-Z0-9_.-]{0,79}\.md$`)

// Validate checks the operation against the actual source. An empty source means absent.
func (e Edit) Validate(previous, version string) error {
	if !knowledge.MatchString(e.Path) || len(e.Text) > 65536 || !utf8.ValidString(e.Text) ||
		(e.Action != "remove" && strings.TrimSpace(e.Text) == "") || strings.ContainsAny(e.Text, "\x00\r\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069") {
		return errors.New("expected one knowledge path and plain UTF-8 Markdown up to 64 KiB")
	}
	switch e.Action {
	case "add":
		if previous != "" || e.Base != "new" {
			return errors.New("record already exists or base is invalid")
		}
	case "update", "remove":
		if previous == "" || e.Base != version || previous == e.Text {
			return errors.New("missing, unchanged or stale record")
		}
	default:
		return errors.New("unknown operation")
	}
	if e.Action == "remove" && e.Text != "" || e.Text == Retired {
		return errors.New("a deletion must have empty text and no placeholder")
	}
	return nil
}

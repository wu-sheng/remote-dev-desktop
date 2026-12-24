package memory

import (
	"encoding/json"
	"strings"

	"github.com/wu-sheng/remote-dev-desktop/internal/memorychange"
)

// A reader may return a suggestion. Resolve the old text and base from the
// records we supplied, never from a model or an earlier turn.
type Preview struct {
	memorychange.Edit
	Previous string `json:"previous"`
}

func preview(answer string, q Question, records []Record) (*Preview, error) {
	raw := strings.TrimSpace(answer)
	if strings.HasPrefix(raw, "```json\n") && strings.HasSuffix(raw, "```") {
		raw = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(raw, "```json\n"), "```"))
	}
	var suggestion struct {
		Action string `json:"action"`
		Path   string `json:"path"`
		Text   string `json:"text"`
	}
	if !strings.HasPrefix(raw, "{") || json.Unmarshal([]byte(raw), &suggestion) != nil || suggestion.Action == "" {
		return nil, nil
	}
	p := &Preview{Edit: memorychange.Edit{Action: suggestion.Action, Path: suggestion.Path, Text: suggestion.Text, Base: "new"}}
	for _, r := range records {
		if p.Path == r.Path {
			p.Previous = r.Text
			p.Base = r.Version
			break
		}
	}
	if p.Action == "remove" {
		p.Text = memorychange.Retired
	}
	if p.Action == "add" && (len(q.Paths) > 0 || q.Repo != "" && !strings.HasPrefix(strings.ToLower(p.Path), "knowledge/"+strings.ToLower(q.Repo)+"/")) {
		return nil, &inputError{"clear the selection and choose the target project before adding a new record"}
	}
	if err := p.Validate(p.Previous, p.Base); err != nil {
		return nil, &inputError{"no change prepared: " + err.Error() + ". Select the exact record or clarify your request."}
	}
	return p, nil
}

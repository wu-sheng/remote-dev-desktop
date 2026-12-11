package usage

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

// claudeLineAt builds a Claude Code assistant line with the session fields set.
func claudeLineAt(t *testing.T, id string, at time.Time, session, cwd, entrypoint string, in, out int64) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": "assistant", "timestamp": at.Format(time.RFC3339), "sessionId": session, "cwd": cwd, "entrypoint": entrypoint,
		"message": map[string]any{"id": "msg_" + id, "model": "claude-opus-5-5",
			"usage": map[string]any{"input_tokens": in, "output_tokens": out}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func writeAOESessions(t *testing.T, aoeDir string) string {
	t.Helper()
	write(t, filepath.Join(aoeDir, "profiles", "main", "sessions.json"), `[
  {"id": "aoe1", "title": "User Root", "group_path": "General", "acp_session_id": "sA",
   "agent_session_binding": {"session_id": "sA"}},
  {"id": "aoe2", "title": "graalvm sync", "group_path": "schedules", "acp_session_id": "k1"},
  {"id": "aoe3", "title": "Codex root", "group_path": "General", "acp_session_id": "th-aoe"}
]`)
	return filepath.Join(aoeDir, "config.toml")
}

func TestReadAOESessions(t *testing.T) {
	idx := readAOESessions(writeAOESessions(t, t.TempDir()))
	if a := idx["sA"]; a.id != "aoe1" || a.title != "User Root" || a.group != "General" {
		t.Fatalf("sA = %+v", a)
	}
	if idx["k1"].id != "aoe2" || len(idx) != 3 {
		t.Fatalf("index = %+v", idx)
	}
}

func TestClaudeActiveSessions(t *testing.T) {
	dir := t.TempDir()
	aoe := readAOESessions(writeAOESessions(t, t.TempDir()))
	proj := filepath.Join(dir, "projects", "-home-u")
	// An aoe session, its subagent (lines carry the parent's session id), a `claude -p` run
	// outside aoe, and an aoe session last used before the window.
	write(t, filepath.Join(proj, "sA.jsonl"), claudeLineAt(t, "1", now.Add(-5*time.Minute), "sA", "/home/u", "sdk-ts", 10, 5))
	write(t, filepath.Join(proj, "sA", "subagents", "agent-1.jsonl"), claudeLineAt(t, "2", now.Add(-3*time.Minute), "sA", "/home/u", "sdk-ts", 7, 3))
	write(t, filepath.Join(proj, "sC.jsonl"), claudeLineAt(t, "3", now.Add(-2*time.Minute), "sC", "/work/proj", "sdk-cli", 1, 1))
	write(t, filepath.Join(proj, "sOld.jsonl"), claudeLineAt(t, "4", now.Add(-30*time.Minute), "sA", "/home/u", "sdk-ts", 100, 100))

	s := newClaudeSource(dir)
	s.scan(now)
	act := summarizeActive(now, s.recent(now), aoe)
	if act.Window != "15m" || len(act.Sessions) != 2 {
		t.Fatalf("active = %+v", act)
	}
	run, root := act.Sessions[0], act.Sessions[1] // most recent first
	if run.ID != "" || run.Name != "proj" || run.Via != "outside aoe · claude -p" || run.Input != 1 {
		t.Errorf("outside run = %+v", run)
	}
	if root.ID != "aoe1" || root.Name != "User Root" || root.Group != "General" || root.Input != 17 || root.Output != 8 || root.Requests != 2 {
		t.Errorf("aoe session = %+v", root)
	}
	if !root.Last.Equal(now.Add(-3 * time.Minute)) {
		t.Errorf("last = %v", root.Last)
	}

	// Fifteen minutes on, everything has left the window.
	later := now.Add(16 * time.Minute)
	s.scan(later)
	if act := summarizeActive(later, s.recent(later), aoe); len(act.Sessions) != 0 {
		t.Errorf("after the window: %+v", act.Sessions)
	}
}

func TestCodexActiveSessionOutsideAOE(t *testing.T) {
	dir := t.TempDir()
	meta := `{"timestamp":"2026-12-11T07:58:00Z","type":"session_meta","payload":{"id":"th-x","cwd":"/w/remote-dev-desktop","originator":"codex_exec","source":{"subagent":"review"}}}` + "\n"
	write(t, filepath.Join(dir, "sessions", "2026", "12", "11", "rollout-x.jsonl"), meta+codexEvent("2026-12-11T07:59:00Z", 120, 100, 120, 100, 80, 20))
	s := newCodexSource(dir)
	s.scan(now)
	act := summarizeActive(now, s.recent(now), readAOESessions(writeAOESessions(t, t.TempDir())))
	if len(act.Sessions) != 1 {
		t.Fatalf("active = %+v", act)
	}
	if x := act.Sessions[0]; x.Name != "remote-dev-desktop" || x.Via != "outside aoe · codex exec review" || x.Input != 20 || x.CacheRead != 80 {
		t.Errorf("session = %+v", x)
	}
}

func TestKiroActiveSession(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "sessions", "cli", "k1.json"), `{"session_id":"k1","cwd":"/s/graalvm","session_state":{"conversation_metadata":{"user_turn_metadatas":[
	  {"end_timestamp":"2026-12-11T07:56:00Z","model":"claude-opus-5.5","input_token_count":5,"output_token_count":2,"metering_usage":[{"value":1.5,"unit":"credit"}]},
	  {"end_timestamp":"2026-12-11T07:00:00Z","model":"claude-opus-5.5","input_token_count":5,"output_token_count":2,"metering_usage":[{"value":9,"unit":"credit"}]}]}}}`)
	s := newKiroSource(dir)
	s.scan(now)
	act := summarizeActive(now, s.recent(now), readAOESessions(writeAOESessions(t, t.TempDir())))
	if len(act.Sessions) != 1 || act.Sessions[0].Name != "graalvm sync" || act.Sessions[0].Credits != 1.5 {
		t.Fatalf("active = %+v", act.Sessions)
	}
}

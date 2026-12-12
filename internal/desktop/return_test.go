package desktop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func returnReadState(t *testing.T, path string) channelsState {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var s channelsState
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func returnSeed(t *testing.T, path string, s channelsState) {
	t.Helper()
	b, _ := json.Marshal(s)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

const returnWin = "window-aaaa"

func TestReturnLeavingSurvivesRestartAndPassiveHeartbeats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "channels.json")
	c := slackUp(NewChannels(path, nil))
	if _, err := c.SetMode(ModeLeaving); err != nil {
		t.Fatal(err)
	}
	c = slackUp(NewChannels(path, nil)) // restart
	c.Heartbeat(returnWin, false, false)
	c.Heartbeat(returnWin, true, true) // gone is not a return
	if m := c.Mode().Mode; m != ModeLeaving {
		t.Fatalf("mode %q, want leaving", m)
	}
	if s := returnReadState(t, path); s.Mode != ModeLeaving {
		t.Fatalf("file mode %q", s.Mode)
	}
}

func TestReturnActiveHeartbeatSwitchesToAuto(t *testing.T) {
	path := filepath.Join(t.TempDir(), "channels.json")
	c := slackUp(NewChannels(path, nil))
	now := time.UnixMilli(5_000_000_000_000)
	c.now = func() time.Time { return now }
	before, _ := c.SetMode(ModeLeaving)
	now = now.Add(time.Minute)
	v := c.Heartbeat(returnWin, true, false)
	if v.Mode != ModeAuto || v.Rev <= before.Rev {
		t.Fatalf("view %+v after %+v", v, before)
	}
	s := returnReadState(t, path)
	if s.Mode != ModeAuto || s.WebAt != now.UnixMilli() || !s.Online {
		t.Fatalf("file %+v", s)
	}
}

func TestReturnManualAutoSetsWebAt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "channels.json")
	c := slackUp(NewChannels(path, nil))
	now := time.UnixMilli(5_000_000_000_000)
	c.now = func() time.Time { return now }
	c.SetMode(ModeLeaving)
	now = now.Add(time.Minute)
	if _, err := c.SetMode(ModeAuto); err != nil {
		t.Fatal(err)
	}
	if s := returnReadState(t, path); s.Mode != ModeAuto || s.WebAt != now.UnixMilli() {
		t.Fatalf("file %+v", s)
	}
}

func TestReturnRollsBackOnWriteFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "channels.json")
	c := slackUp(NewChannels(path, nil))
	before, _ := c.SetMode(ModeLeaving)
	// A non-empty directory in the file's place makes every rename fail.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	v := c.Heartbeat(returnWin, true, false)
	if v != before || c.webAt != 0 {
		t.Fatalf("view %+v webAt %d, want %+v and 0", v, c.webAt, before)
	}
	if _, err := c.SetMode(ModeAuto); err == nil {
		t.Fatal("SetMode succeeded with an unwritable file")
	}
	if v := c.Mode(); v != before || c.webAt != 0 {
		t.Fatalf("view %+v webAt %d after failed SetMode", v, c.webAt)
	}
}

func TestReturnRestartGrace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "channels.json")
	start := time.Now()

	returnSeed(t, path, channelsState{Mode: ModeAuto, Online: true, UpdatedAt: start.UnixMilli()})
	c := slackUp(NewChannels(path, nil))
	c.refresh()
	if !returnReadState(t, path).Online {
		t.Fatal("fresh online file lost online during the grace")
	}
	c.now = func() time.Time { return start.Add(restartGrace + time.Second) }
	c.refresh()
	if returnReadState(t, path).Online {
		t.Fatal("still online after the grace")
	}

	// A tab's report ends the grace at once.
	returnSeed(t, path, channelsState{Mode: ModeAuto, Online: true, UpdatedAt: time.Now().UnixMilli()})
	c = slackUp(NewChannels(path, nil))
	c.Heartbeat(returnWin, false, true)
	if returnReadState(t, path).Online {
		t.Fatal("grace kept after a tab reported")
	}

	// A stale or offline file gets no grace.
	for _, s := range []channelsState{
		{Mode: ModeAuto, Online: true, UpdatedAt: time.Now().Add(-time.Hour).UnixMilli()},
		{Mode: ModeAuto, Online: false, UpdatedAt: time.Now().UnixMilli()},
	} {
		returnSeed(t, path, s)
		c = slackUp(NewChannels(path, nil))
		c.refresh()
		if returnReadState(t, path).Online {
			t.Fatalf("grace given for %+v", s)
		}
	}
}

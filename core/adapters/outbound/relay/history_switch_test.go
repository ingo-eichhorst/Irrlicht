package relay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

// errorLog keeps the errors that were logged.
type errorLog struct{ lines []string }

func (l *errorLog) LogInfo(_, _, _ string)                                  {}
func (l *errorLog) LogError(_, _, msg string)                               { l.lines = append(l.lines, msg) }
func (l *errorLog) LogProcessingTime(_, _ string, _ int64, _ int, _ string) {}
func (l *errorLog) Close() error                                            { return nil }

func TestHistorySwitchStartValue(t *testing.T) {
	for name, tc := range map[string]struct {
		env, file string
		on        bool
		logged    string
	}{
		"nothing set":                        {"", "", true, ""},
		"environment 0":                      {"0", "", false, ""},
		"environment false":                  {"false", "", false, ""},
		"environment 1":                      {"1", "", true, ""},
		"environment that cannot be read":    {"offf", "", false, envRelayHistory},
		"kept off":                           {"", `{"share":false}`, false, ""},
		"kept on":                            {"", `{"share":true}`, true, ""},
		"kept off wins over environment 1":   {"1", `{"share":false}`, false, ""},
		"environment 0 over kept on":         {"0", `{"share":true}`, false, ""},
		"a file that is not JSON":            {"", `share: false`, false, historySwitchFilename},
		"a file without the value":           {"", `{}`, false, historySwitchFilename},
		"a file with another kind of value":  {"", `{"share":"no"}`, false, historySwitchFilename},
		"an empty file":                      {"", " ", false, historySwitchFilename},
		"blanks around the environment text": {" 0 ", "", false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(envRelayHistory, tc.env)
			dir := t.TempDir()
			if tc.file != "" {
				if err := os.WriteFile(filepath.Join(dir, historySwitchFilename), []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			log := &errorLog{}
			if got := LoadHistorySwitch(dir, log).On(); got != tc.on {
				t.Errorf("on = %v, want %v", got, tc.on)
			}
			out := strings.Join(log.lines, "\n")
			if (out != "") != (tc.logged != "") || !strings.Contains(out, tc.logged) {
				t.Errorf("logged %q, want it to name %q", out, tc.logged)
			}
		})
	}
	t.Run("a file that cannot be opened", func(t *testing.T) {
		t.Setenv(envRelayHistory, "")
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, historySwitchFilename), 0o700); err != nil {
			t.Fatal(err)
		}
		log := &errorLog{}
		if LoadHistorySwitch(dir, log).On() || len(log.lines) != 1 {
			t.Errorf("the switch is on, or nothing was logged: %v", log.lines)
		}
	})
}

func TestHistorySwitchKeepsItsState(t *testing.T) {
	t.Setenv(envRelayHistory, "")
	dir := filepath.Join(t.TempDir(), "not", "there", "yet")
	for _, on := range []bool{false, true, false} {
		s := LoadHistorySwitch(dir, nil)
		s.Set(on)
		if s.On() != on {
			t.Errorf("after Set(%v) the switch says %v", on, s.On())
		}
		if got := LoadHistorySwitch(dir, nil).On(); got != on {
			t.Errorf("after a restart the switch is %v, want %v", got, on)
		}
	}
	info, err := os.Stat(filepath.Join(dir, historySwitchFilename))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file: %v %v, want mode 0600", info, err)
	}
}

// TestHistorySwitchEnvironmentKeepsItOff: the app sends its own switch, which is
// on by default, to a daemon that it finds running.
func TestHistorySwitchEnvironmentKeepsItOff(t *testing.T) {
	for _, env := range []string{"0", "nonsense"} {
		t.Setenv(envRelayHistory, env)
		dir := t.TempDir()
		log := &errorLog{}
		s := LoadHistorySwitch(dir, log)
		log.lines = nil
		s.Set(true)
		if s.On() || len(log.lines) != 1 || !strings.Contains(log.lines[0], envRelayHistory) {
			t.Errorf("%q: on=%v, logged %v: want it to stay off and the log to say why", env, s.On(), log.lines)
		}
		if _, err := os.Stat(filepath.Join(dir, historySwitchFilename)); !os.IsNotExist(err) {
			t.Errorf("%q: the refused choice was kept: %v", env, err)
		}
	}
}

func TestHistorySwitchThatCannotBeKept(t *testing.T) {
	t.Setenv(envRelayHistory, "")
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	log := &errorLog{}
	s := LoadHistorySwitch(file, log) // a folder that is a file
	log.lines = nil
	s.Set(false)
	if s.On() || len(log.lines) != 1 {
		t.Errorf("on=%v, logged %v: want it off for now and one line that it is not kept", s.On(), log.lines)
	}
}

// usageController publishes log with the switch kept in dir.
func usageController(t *testing.T, log *fakeUsageLog, dir string) *PublishController {
	t.Helper()
	snap := func() ([]*session.SessionState, []AgentInfo) { return nil, nil }
	c := NewPublishController(t.Context(), Identity{DaemonID: "d1"}, newFakeBroadcaster(), snap, nil)
	c.ShareHistory(log, LoadHistorySwitch(dir, nil))
	return c
}

// nextHello reads frames until a new connection introduces itself.
func nextHello(t *testing.T, tr *testRelay) Hello {
	t.Helper()
	const limit = 10 * time.Second
	deadline := time.After(limit)
	for {
		select {
		case data := <-tr.frames:
			if FrameType(data) == MsgHello {
				var h Hello
				mustUnmarshal(t, data, &h)
				return h
			}
		case <-deadline:
			t.Fatalf("no new connection within %s", limit)
		}
	}
}

// TestPublishControllerSharesHistoryByDefault also turns the switch: each change
// has to start a new connection, because the relay drops the rows with the old.
func TestPublishControllerSharesHistoryByDefault(t *testing.T) {
	t.Setenv(envRelayHistory, "")
	tr := newUsageTestRelay(t)
	log := &fakeUsageLog{}
	log.add(3)
	dir := t.TempDir()
	c := usageController(t, log, dir)

	c.Apply(PublishConfig{Enabled: true, URL: tr.url})
	got := &received{}
	got.read(t, tr, "the log of a daemon with nothing set", (*received).complete)
	got.inOrder(t, 3)

	on, off := true, false
	c.Apply(PublishConfig{Enabled: true, URL: tr.url, History: &off})
	if h := nextHello(t, tr); h.UsageLog != UsageLogNotShared {
		t.Errorf("after the switch went off: hello says %q", h.UsageLog)
	}
	opened := log.timesOpened()
	// The same settings again, and a restart of the daemon.
	c.mu.Lock()
	fwd := c.fwd
	c.mu.Unlock()
	c.Apply(PublishConfig{Enabled: true, URL: tr.url})
	if c.fwd != fwd {
		t.Error("the same settings started a new connection")
	}
	c.Apply(PublishConfig{})
	again := usageController(t, log, dir)
	again.Apply(PublishConfig{Enabled: true, URL: tr.url})
	if h := nextHello(t, tr); h.UsageLog != UsageLogNotShared {
		t.Errorf("after a restart: hello says %q", h.UsageLog)
	}
	if n := log.timesOpened() - opened; n != 0 {
		t.Errorf("the log was opened %d times while the switch was off", n)
	}

	again.Apply(PublishConfig{Enabled: true, URL: tr.url, History: &on})
	if h := nextHello(t, tr); h.UsageLog != UsageLogShared {
		t.Errorf("after the switch went on: hello says %q", h.UsageLog)
	}
}

func TestPublishControllerHistoryChoice(t *testing.T) {
	log := &errorLog{}
	c := NewPublishController(t.Context(), Identity{DaemonID: "d1"}, newFakeBroadcaster(), nil, log)
	for value, want := range map[string]bool{"true": true, "false": false} {
		if got := c.HistoryChoice(value); *got != want || len(log.lines) != 0 {
			t.Errorf("%s: got %v, logged %v: want %v and no line", value, *got, log.lines, want)
		}
	}
	for _, value := range []string{"null", `"true"`, "1", "{}"} {
		log.lines = nil
		if got := c.HistoryChoice(value); *got || len(log.lines) != 1 {
			t.Errorf("%s: got %v, logged %v: want off and one line", value, *got, log.lines)
		}
	}
}

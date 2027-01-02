package tailer

import (
	"bytes"
	"log"
	"strings"
	"testing"
)

// TestTailer_PrunedTaskLogHasNoSubject: the daemon's log is no place for the
// conversation (#2372), and a task's subject is the agent's own words.
func TestTailer_PrunedTaskLogHasNoSubject(t *testing.T) {
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(old) })

	path := writeTranscriptLines(t, []map[string]interface{}{
		{"timestamp": ts(0), "task": map[string]interface{}{"op": "create", "subject": "zqsecret plan"}},
		{"timestamp": ts(1), "snap": []interface{}{}},
	})
	if _, err := newTaskStampTestTailer(path).TailAndProcess(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "pruning pending task id=1") {
		t.Fatalf("the pruned task was not logged, so the check below says nothing: %q", out.String())
	}
	if strings.Contains(out.String(), "zqsecret") {
		t.Errorf("the log holds the task's subject: %q", out.String())
	}
}

package agentwiring

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/application/replayengine"
	"irrlicht/core/domain/access"
)

// TestReadAccess_OnRecordedSessions reads every committed transcript. An adapter
// whose parser reports tool calls must say so (agent.Agent.ReadsAccess), and the
// other way round, or a session of it is shown as not watched, or never. No name
// of a target may be anything but a path, a host, or the name of a database or a
// secret.
func TestReadAccess_OnRecordedSessions(t *testing.T) {
	factories := ParserFactories(agents.All())
	var mu sync.Mutex
	calls, targets := map[string]int{}, map[string]int{}
	eachRecording(t, func(t *testing.T, name, path, adapter string) {
		res, err := replayengine.ReplayTranscript(path, replayengine.Options{
			Adapter: adapter, Parser: factories[adapter](), DisableModelConfigFallback: true, EmitMetricsTimeline: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		for _, p := range res.MetricsTimeline {
			if p.Metrics.PassAccess == nil {
				continue
			}
			for _, c := range p.Metrics.PassAccess.Calls {
				calls[adapter]++
				for _, target := range c.Targets {
					targets[adapter]++
					if target.Name == "" {
						continue
					}
					if target.Area == access.File && !filepath.IsAbs(target.Name) || len(target.Name) > 4096 || strings.ContainsAny(target.Name, "\n\r\x00") {
						t.Errorf("%s: %s names %q", name, c.Tool, target.Name)
					}
				}
			}
		}
	})
	reads := agents.AccessReaders(agents.All())
	for _, a := range agents.All() {
		id := a.Identity.Name
		if (calls[id] > 0) != reads[id] {
			t.Errorf("%s: %d calls in its recordings, ReadsAccess %v", id, calls[id], reads[id])
		}
		if reads[id] && targets[id] == 0 {
			t.Errorf("%s: no target in %d calls", id, calls[id])
		}
	}
	t.Logf("calls %v, targets %v", calls, targets)
}

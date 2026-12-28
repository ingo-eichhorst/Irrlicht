package services

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

// bundleBuilder accumulates tar entries, redacting every payload, and collects
// per-artifact errors for an in-band collection-errors.txt.
type bundleBuilder struct {
	tw   *tar.Writer
	red  *Redactor
	now  time.Time
	errs []string
}

func (b *bundleBuilder) errf(format string, a ...any) {
	b.errs = append(b.errs, fmt.Sprintf(format, a...))
}

func (b *bundleBuilder) addBytes(name string, data []byte) {
	hdr := &tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), ModTime: b.now}
	if err := b.tw.WriteHeader(hdr); err != nil {
		b.errf("%s: header: %v", name, err)
		return
	}
	if _, err := b.tw.Write(data); err != nil {
		b.errf("%s: write: %v", name, err)
	}
}

func (b *bundleBuilder) addText(name, s string) { b.addBytes(name, b.red.Bytes([]byte(s))) }

func (b *bundleBuilder) addJSON(name string, v any) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		b.errf("%s: marshal: %v", name, err)
		return
	}
	b.addBytes(name, b.red.Bytes(data))
}

// addRawFile copies a file verbatim (then redacted). A missing file is not an
// error — the artifact simply doesn't exist on this install.
func (b *bundleBuilder) addRawFile(name, path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			b.errf("%s: read %s: %v", name, path, err)
		}
		return
	}
	b.addBytes(name, b.red.Bytes(data))
}

func (s *DiagnosticsService) addInstances(b *bundleBuilder) {
	s.copyDir(b, s.paths.InstancesDir, "instances/", func(name string) bool {
		return strings.HasSuffix(name, ".json") && !strings.Contains(name, ".tmp")
	})
}

func (s *DiagnosticsService) addLedgers(b *bundleBuilder) {
	s.copyDir(b, s.paths.LedgerDir, "ledgers/", func(name string) bool {
		return strings.HasSuffix(name, ".ledger.json")
	})
}

// copyDir copies every matching top-level file from dir into the bundle under
// prefix. A missing dir is silently skipped; a readdir error is recorded.
func (s *DiagnosticsService) copyDir(b *bundleBuilder, dir, prefix string, match func(name string) bool) {
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			b.errf("%sreaddir %s: %v", prefix, dir, err)
		}
		return
	}
	for _, e := range entries {
		if e.IsDir() || !match(e.Name()) {
			continue
		}
		b.addRawFile(prefix+e.Name(), filepath.Join(dir, e.Name()))
	}
}

// addLogs writes a single, size-bounded events.log into the bundle.
func (s *DiagnosticsService) addLogs(b *bundleBuilder) {
	if data := gatherTrimmedLog(s.paths.LogsDir, maxBundleLogBytes); data != nil {
		b.addBytes("events.log", b.red.Bytes(data))
	}
}

// gatherTrimmedLog returns at most budget bytes of event log: the newest bytes
// across events.log and its rotations (events.log.1…5), concatenated
// oldest-first. The newest file wins the budget first; when a file overflows
// the remaining budget, only its newest tail (from a line boundary) is kept.
// Returns nil when logsDir is empty or no log files exist.
func gatherTrimmedLog(logsDir string, budget int) []byte {
	if logsDir == "" {
		return nil
	}
	names := []string{"events.log"}
	for i := 1; i <= 5; i++ {
		names = append(names, fmt.Sprintf("events.log.%d", i))
	}
	var chunks [][]byte // newest-first
	for _, n := range names {
		if budget <= 0 {
			break
		}
		data, err := os.ReadFile(filepath.Join(logsDir, n))
		if err != nil {
			continue // a missing rotation is normal
		}
		if len(data) > budget {
			data = tailFromLineBoundary(data, budget)
			budget = 0
		} else {
			budget -= len(data)
		}
		chunks = append(chunks, data)
	}
	if len(chunks) == 0 {
		return nil
	}
	var buf bytes.Buffer
	for i := len(chunks) - 1; i >= 0; i-- { // oldest-first
		buf.Write(chunks[i])
	}
	return buf.Bytes()
}

// processInfo is the per-PID liveness/argv view shared by liveness.json (bound
// sessions) and processes.json (the full per-adapter landscape).
type processInfo struct {
	PID                   int      `json:"pid"`
	Alive                 bool     `json:"alive"`
	Argv                  []string `json:"argv,omitempty"`
	CWD                   string   `json:"cwd,omitempty"`
	IsInfraArgv           bool     `json:"is_infra_argv"`
	MatchesAdapterPattern bool     `json:"matches_adapter_pattern"`
}

func (s *DiagnosticsService) procInfo(pid int, exclude func([]string) bool, red *Redactor) processInfo {
	argv, _ := s.obs.ArgvOf(pid)
	cwd, _ := s.obs.CWDOf(pid)
	alive := s.isAlive(pid)
	isInfra := exclude != nil && exclude(argv)
	return processInfo{
		PID:                   pid,
		Alive:                 alive,
		Argv:                  red.Argv(argv),
		CWD:                   red.String(cwd),
		IsInfraArgv:           isInfra,
		MatchesAdapterPattern: alive && !isInfra,
	}
}

type livenessEntry struct {
	SessionID             string   `json:"session_id"`
	Adapter               string   `json:"adapter"`
	ClaimedPID            int      `json:"claimed_pid"`
	Alive                 bool     `json:"alive"`
	CurrentArgv           []string `json:"current_argv,omitempty"`
	CurrentCWD            string   `json:"current_cwd,omitempty"`
	IsInfraArgv           bool     `json:"is_infra_argv"`
	MatchesAdapterPattern bool     `json:"matches_adapter_pattern"`
}

// liveness reports, per PID-bound session, whether the claimed PID is still the
// session it was bound to — the direct #727 diagnosis: a live process whose
// argv the adapter rejects (is_infra_argv:true, matches_adapter_pattern:false)
// is a ghost binding.
func (s *DiagnosticsService) liveness(sessions []*session.SessionState, red *Redactor) []livenessEntry {
	excluder := s.excluderByAdapter()
	out := make([]livenessEntry, 0, len(sessions))
	for _, ss := range sessions {
		if ss.PID <= 0 {
			continue
		}
		info := s.procInfo(ss.PID, excluder(ss.Adapter), red)
		out = append(out, livenessEntry{
			SessionID:             ss.SessionID,
			Adapter:               ss.Adapter,
			ClaimedPID:            ss.PID,
			Alive:                 info.Alive,
			CurrentArgv:           info.Argv,
			CurrentCWD:            info.CWD,
			IsInfraArgv:           info.IsInfraArgv,
			MatchesAdapterPattern: info.MatchesAdapterPattern,
		})
	}
	return out
}

type adapterProcesses struct {
	Adapter   string        `json:"adapter"`
	Processes []processInfo `json:"processes"`
}

// processes enumerates every live process matching each adapter's matcher — the
// superset of liveness's bound PIDs. It catches unbound infra processes that
// became ghost pre-sessions (#644/#645), which the session-scoped view misses.
func (s *DiagnosticsService) processes(red *Redactor) []adapterProcesses {
	out := make([]adapterProcesses, 0, len(s.agents))
	for _, a := range s.agents {
		var pids []int
		switch m := a.Process.Match.(type) {
		case agent.ExactName:
			pids, _ = s.obs.FindByName(m.Name)
		case agent.CommandPattern:
			if m.Regex != nil {
				pids, _ = s.obs.FindByCmdline(m.Regex.String())
			}
		}
		if len(pids) == 0 {
			continue
		}
		sort.Ints(pids)
		procs := make([]processInfo, 0, len(pids))
		for _, pid := range pids {
			procs = append(procs, s.procInfo(pid, a.Process.SkipsPreSession, red))
		}
		out = append(out, adapterProcesses{Adapter: a.Identity.Name, Processes: procs})
	}
	return out
}

// excluderByAdapter resolves an adapter name to its infra-argv predicate (or
// nil if it declares none). An empty adapter name resolves to Claude Code.
func (s *DiagnosticsService) excluderByAdapter() func(adapter string) func([]string) bool {
	m := make(map[string]func([]string) bool, len(s.agents))
	for _, a := range s.agents {
		if a.Process.ExcludeArgv != nil {
			m[a.Identity.Name] = a.Process.ExcludeArgv
		}
	}
	return func(adapter string) func([]string) bool {
		if adapter == "" {
			adapter = s.defaultAdapter
		}
		return m[adapter]
	}
}

func (s *DiagnosticsService) versionText(now time.Time) string {
	return fmt.Sprintf("irrlichd version %s\ngenerated %s\n",
		s.version, now.UTC().Format(time.RFC3339))
}

func systemText() string {
	host, _ := os.Hostname()
	return fmt.Sprintf("os: %s\narch: %s\ngo: %s\nnum_cpu: %d\nhostname: %s\n",
		runtime.GOOS, runtime.GOARCH, runtime.Version(), runtime.NumCPU(), host)
}

func (s *DiagnosticsService) configView() any {
	return struct {
		MaxSessionAge   string `json:"max_session_age"`
		ReadySessionTTL string `json:"ready_session_ttl"`
		PermissionMode  string `json:"permission_mode"`
	}{
		MaxSessionAge:   s.cfg.MaxSessionAge.String(),
		ReadySessionTTL: s.cfg.ReadySessionTTL.String(),
		PermissionMode:  s.cfg.PermissionMode,
	}
}

// stateView is the diagnostics bundle's state.json. One count per canonical
// state — error_count joins the other three in #1801, for the same reason as
// the /state endpoint: a bundle whose buckets don't sum to session_count is
// worse than useless when the thing being diagnosed is a red session.
//
// The tally is by map key rather than by switch, so the loop carries no
// enumeration that can go silently incomplete when the vocabulary grows;
// only the readout below names states, and it has to.
func stateView(sessions []*session.SessionState, now time.Time) any {
	view := struct {
		SessionCount int    `json:"session_count"`
		WorkingCount int    `json:"working_count"`
		WaitingCount int    `json:"waiting_count"`
		ReadyCount   int    `json:"ready_count"`
		ErrorCount   int    `json:"error_count"`
		GeneratedAt  string `json:"generated_at"`
	}{
		SessionCount: len(sessions),
		GeneratedAt:  now.UTC().Format(time.RFC3339),
	}
	byState := map[string]int{}
	for _, ss := range sessions {
		byState[ss.State]++
	}
	view.WorkingCount = byState[session.StateWorking]
	view.WaitingCount = byState[session.StateWaiting]
	view.ReadyCount = byState[session.StateReady]
	view.ErrorCount = byState[session.StateError]
	return view
}

// tailFromLineBoundary returns the last n bytes of data, advanced to the first
// newline so the slice never begins mid-line. data shorter than n is returned
// whole.
func tailFromLineBoundary(data []byte, n int) []byte {
	if len(data) <= n {
		return data
	}
	tail := data[len(data)-n:]
	if i := bytes.IndexByte(tail, '\n'); i >= 0 && i+1 < len(tail) {
		tail = tail[i+1:]
	}
	return tail
}

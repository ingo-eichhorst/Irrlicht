// diagnostics_numbers_only.go keeps the text of numbers-only sessions (#2372)
// out of the diagnostics bundle. The bundle applies the list itself: --diagnose
// runs without a daemon, over files that may be older than the list.
package services

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"irrlicht/core/domain/session"
)

// hideCoveredSessions drops the text of the covered sessions in place and keeps
// the arguments of their processes out of everything red is used for.
func (s *DiagnosticsService) hideCoveredSessions(sessions []*session.SessionState, red *Redactor) {
	red.noArgv = map[int]bool{}
	for _, ss := range sessions {
		if s.numbersOnly.Apply(ss, "") {
			red.noArgv[ss.PID] = true
		}
	}
}

// addInstancesWithoutText writes the stored session files: a covered one
// without its text, every other one as it is. A file that cannot be read as a
// session is left out and named, since nobody can say which folder it is from.
func (s *DiagnosticsService) addInstancesWithoutText(b *bundleBuilder) {
	s.eachFile(b, s.paths.InstancesDir, "instances/", isInstanceFile, func(name, path string) {
		data, err := os.ReadFile(path)
		if err != nil {
			b.errf("%s: read: %v", name, err)
			return
		}
		var ss session.SessionState
		if err := json.Unmarshal(data, &ss); err != nil {
			b.errf("%s: left out, its folder is not known: %v", name, err)
			return
		}
		if s.numbersOnly.Apply(&ss, "") {
			b.addJSON(name, &ss)
			return
		}
		b.addBytes(name, b.red.Bytes(data))
	})
}

// addOpenLedgers writes the ledgers of the sessions that are not covered. A
// ledger does not name its folder, so one that belongs to no listed session
// stays out too.
func (s *DiagnosticsService) addOpenLedgers(b *bundleBuilder, sessions []*session.SessionState) {
	open := map[string]bool{}
	for _, ss := range sessions {
		if ss.NumbersOnly == "" && ss.TranscriptPath != "" {
			open[s.ledgerFilename(ss.TranscriptPath)] = true
		}
	}
	s.copyDir(b, s.paths.LedgerDir, "ledgers/", func(name string) bool { return open[name] })
}

func isInstanceFile(name string) bool {
	return strings.HasSuffix(name, ".json") && !strings.Contains(name, ".tmp")
}

// eachFile calls visit for every matching top-level file of dir. A missing dir
// is silently skipped; a readdir error is recorded.
func (s *DiagnosticsService) eachFile(b *bundleBuilder, dir, prefix string, match func(name string) bool, visit func(name, path string)) {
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
		if !e.IsDir() && match(e.Name()) {
			visit(prefix+e.Name(), filepath.Join(dir, e.Name()))
		}
	}
}

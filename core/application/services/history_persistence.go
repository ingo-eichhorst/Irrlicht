package services

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type historyFile struct {
	Version  int                            `json:"version"`
	Sessions map[string]map[string][]string `json:"sessions"`
}

// Load restores state from saveDir/history.json. Silent on missing or corrupt
// files — the tracker just starts empty.
func (h *HistoryTracker) Load() {
	if h.saveDir == "" {
		return
	}
	b, err := os.ReadFile(filepath.Join(h.saveDir, "history.json"))
	if err != nil {
		return
	}
	var hf historyFile
	if err := json.Unmarshal(b, &hf); err != nil || hf.Version != 1 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for sid, granMap := range hf.Sessions {
		// Subagent histories are transient — their sessions are deleted when
		// the parent finishes, so a restored entry can only be a leak. Also
		// one-time-heals files bloated by the pre-#593 eviction gap (deletion
		// paths in PIDManager never evicted history).
		if strings.HasPrefix(sid, "agent-") {
			continue
		}
		sb := newSessionBuffers()
		for gStr, states := range granMap {
			g, err := strconv.Atoi(gStr)
			if err != nil || !validGranularity(g) {
				continue
			}
			sb.bufs[granularityIndex(g)].restore(states)
		}
		h.sessions[sid] = sb
	}
}

func (h *HistoryTracker) save() {
	if h.saveDir == "" {
		return
	}
	h.mu.Lock()
	data := make(map[string]map[string][]string, len(h.sessions))
	for sid, sb := range h.sessions {
		sb.mu.Lock()
		m := make(map[string][]string, 3)
		for _, g := range validGranularities {
			if snap := sb.bufs[granularityIndex(g)].snapshot(); len(snap) > 0 {
				m[strconv.Itoa(g)] = snap
			}
		}
		sb.mu.Unlock()
		if len(m) > 0 {
			data[sid] = m
		}
	}
	h.mu.Unlock()

	b, err := json.Marshal(historyFile{Version: 1, Sessions: data})
	if err != nil {
		return
	}
	if err := os.MkdirAll(h.saveDir, 0700); err != nil {
		return
	}
	tmp := filepath.Join(h.saveDir, "history.json.tmp")
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return
	}
	_ = os.Rename(tmp, filepath.Join(h.saveDir, "history.json"))
}

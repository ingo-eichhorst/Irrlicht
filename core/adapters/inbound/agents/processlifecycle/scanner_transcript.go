package processlifecycle

import (
	"os"
	"path/filepath"

	"irrlicht/core/domain/agent"
)

// probeCWDResidentTranscripts is the per-adapter opt-in probe for agents that
// write transcripts per-project (e.g. aider's .aider.chat.history.md), rather
// than under a fixed watched RootDir:
//   - First sight of the file → emit EventNewSession with TranscriptPath
//   - Subsequent polls where size grew → emit EventActivity
//
// This bypasses the fswatcher (which only watches one fixed RootDir under
// $HOME and filters to .jsonl) so non-JSONL, per-project agents produce the
// same lifecycle event stream as fswatcher-friendly ones.
func (s *Scanner) probeCWDResidentTranscripts() {
	if s.transcriptFilename == "" {
		return
	}

	s.mu.Lock()
	var emit []agent.Event
	for pid, proc := range s.tracked {
		if ev, ok := s.checkTranscriptFile(&proc); ok {
			emit = append(emit, ev)
			s.tracked[pid] = proc
		}
	}
	subs := s.subs
	s.mu.Unlock()

	for _, ev := range emit {
		for _, ch := range subs {
			select {
			case ch <- ev:
			default:
			}
		}
	}
}

// checkTranscriptFile stats one tracked PID's CWD-resident transcript file
// and reports the event to emit — EventNewSession on first sight or
// EventActivity on growth — mutating proc's emitted/size bookkeeping in
// place. ok is false when there's nothing to report this poll.
func (s *Scanner) checkTranscriptFile(proc *trackedProc) (agent.Event, bool) {
	if proc.cwd == "" {
		return agent.Event{}, false
	}
	path := filepath.Join(proc.cwd, s.transcriptFilename)
	info, err := os.Stat(path)
	if err != nil {
		return agent.Event{}, false
	}
	size := info.Size()

	switch {
	case !proc.transcriptEmitted:
		// First sight — announce the transcript.
		ev := agent.Event{
			Type:           agent.EventNewSession,
			SessionID:      proc.sessionID,
			ProjectDir:     proc.projectDir,
			TranscriptPath: path,
			Size:           size,
			CWD:            proc.cwd,
		}
		proc.transcriptEmitted = true
		proc.transcriptSize = size
		return ev, true
	case size != proc.transcriptSize:
		// File grew (or shrank, e.g. on rotation) — emit activity.
		ev := agent.Event{
			Type:           agent.EventActivity,
			SessionID:      proc.sessionID,
			ProjectDir:     proc.projectDir,
			TranscriptPath: path,
			Size:           size,
			CWD:            proc.cwd,
		}
		proc.transcriptSize = size
		return ev, true
	}
	return agent.Event{}, false
}

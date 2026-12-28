package git

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"

	"irrlicht/core/pkg/transcript"
)

// GetCWDFromTranscript extracts the working directory from a transcript file.
// It reads the last ~32KB and returns the LAST cwd found, which reflects the
// agent's current working directory (important for worktree switches).
func (a *Adapter) GetCWDFromTranscript(transcriptPath string) string {
	if transcriptPath == "" {
		return ""
	}
	file, err := os.Open(transcriptPath)
	if err != nil {
		return ""
	}
	defer file.Close()

	// Read from the tail of the file to find the latest CWD.
	stat, err := file.Stat()
	if err != nil {
		return ""
	}
	const maxTail = 32 * 1024
	startPos := int64(0)
	if stat.Size() > maxTail {
		startPos = stat.Size() - maxTail
	}
	if _, err := file.Seek(startPos, 0); err != nil {
		return ""
	}

	var lastCWD string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var data map[string]interface{}
		if err := json.Unmarshal(scanner.Bytes(), &data); err != nil {
			continue
		}
		if cwd := transcript.ExtractCWDFromLine(data); cwd != "" {
			lastCWD = cwd
		}
	}
	if lastCWD == "" {
		lastCWD = cwdFromFallbackSidecars(transcriptPath)
	}
	return lastCWD
}

// cwdFromFallbackSidecars tries each agent-specific sidecar/index convention
// in turn, stopping at the first that resolves a cwd. These are the agents
// whose transcript lines never carry a cwd at all, so GetCWDFromTranscript's
// main scan above always comes up empty for them.
func cwdFromFallbackSidecars(transcriptPath string) string {
	extractors := []func(string) string{
		// Some agents (Kiro CLI) record the cwd only in a metadata sidecar
		// next to the transcript, never in the JSONL lines themselves.
		transcript.ExtractCWDFromSidecar,
		// Antigravity records only its sandbox scratch dir in the transcript
		// body; the real workspace lives in the sibling history.jsonl index,
		// keyed by conversationId (no-op for non-antigravity paths).
		transcript.ExtractCWDFromAntigravityHistory,
		// mistral-vibe never writes cwd into messages.jsonl, and its meta.json
		// sidecar doesn't follow the generic same-basename convention above
		// (fixed filename, cwd nested under environment.working_directory) —
		// see issue #906 (presession promotion can't CWD-match without this).
		transcript.ExtractCWDFromVibeMetaJSON,
		// Junie names the working directory only in a nested
		// CurrentDirectoryUpdatedEvent (which the junie parser surfaces),
		// but a session that never started a task emits none — its project
		// directory lives in the ~/.junie/processes/ sidecar instead.
		transcript.ExtractCWDFromJunieSidecar,
	}
	for _, extract := range extractors {
		if cwd := extract(transcriptPath); cwd != "" {
			return cwd
		}
	}
	return ""
}

// GetBranchFromTranscript tries to extract the gitBranch field from the last
// few lines of a Claude Code transcript file.
func (a *Adapter) GetBranchFromTranscript(transcriptPath string) string {
	if transcriptPath == "" {
		return ""
	}
	file, err := os.Open(transcriptPath)
	if err != nil {
		return ""
	}
	defer file.Close()

	var lines []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
		if len(lines) > 10 {
			lines = lines[1:]
		}
	}

	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		if !strings.Contains(line, "gitBranch") {
			continue
		}
		var data map[string]interface{}
		if err := json.Unmarshal([]byte(line), &data); err == nil {
			if branch, ok := data["gitBranch"].(string); ok && branch != "" {
				return branch
			}
		}
	}
	return ""
}

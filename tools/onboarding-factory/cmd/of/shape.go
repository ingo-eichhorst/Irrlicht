package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"irrlicht/tools/onboarding-factory/internal/shape"
)

// runShape diffs one transcript's FORMAT against a baseline (#2232): the
// record types it writes, the key paths each record type carries, and the
// names of the tools it calls. It exists for a change every spec misses: a
// Mistral Vibe release renamed the tool read_file to read, and back two
// releases later, without a changelog line.
//
//	of shape <transcript> --against <recording-dir> [--agent a] [--json]
//	of shape <transcript> --corpus <agent> [--json] [--repo-root .]
//
// --against compares with one recording, normally the last green recording
// of the same cell; choosing it is the caller's job. Both new and removed
// entries count. --corpus compares with every committed recording of the
// agent, and only new entries count. <transcript> and <recording-dir> may each
// be a recording directory or a transcript file.
//
// Exit codes: 0 no format change; 1 changed (the nightly's yellow input);
// 2 cannot read — a usage error, an agent the discriminator table does not
// describe, a transcript that is not JSONL, an unparsable line, or nothing to
// compare. A run that could not look never exits 0.
func runShape(args []string, stdout, stderr io.Writer) int {
	req, err := parseShapeRequest(args)
	if err != nil {
		writeCommandError(stderr, "of shape", err)
		return exitUsage
	}
	report := req.compare()
	return emitShape(report, req.JSON, stdout, stderr)
}

type shapeRequest struct {
	Transcript, Against, Corpus, Agent, RepoRoot string
	JSON                                         bool
}

func parseShapeRequest(args []string) (shapeRequest, error) {
	fs := newFlagSet("of shape")
	var (
		against  = fs.String("against", "", "recording directory (or transcript) to compare with")
		corpus   = fs.String("corpus", "", "agent whose committed recordings are the baseline")
		agent    = fs.String("agent", "", "agent slug; derived from replaydata/agents/<agent>/ when omitted")
		asJSON   = fs.Bool("json", false, "emit JSON")
		repoRoot = fs.String("repo-root", ".", "repository root (for --corpus)")
	)
	// The transcript is positional and may come before the flags, where the
	// flag package stops parsing, so parse around each positional argument.
	var positional []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return shapeRequest{}, flagParseError{cause: err}
		}
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		positional = append(positional, rest[0])
		rest = rest[1:]
	}
	if len(positional) != 1 {
		return shapeRequest{}, fmt.Errorf("want exactly one transcript or recording directory, got %d", len(positional))
	}
	if (*against == "") == (*corpus == "") {
		return shapeRequest{}, errors.New("pass exactly one of --against <recording-dir> or --corpus <agent>")
	}
	if *corpus != "" && *agent != "" && *agent != *corpus {
		return shapeRequest{}, fmt.Errorf("--agent %q contradicts --corpus %q", *agent, *corpus)
	}
	req := shapeRequest{
		Transcript: absRoot(positional[0]), Corpus: *corpus, Agent: *agent,
		RepoRoot: absRoot(*repoRoot), JSON: *asJSON,
	}
	if *against != "" {
		req.Against = absRoot(*against)
	}
	if req.Agent == "" {
		req.Agent = req.Corpus
	}
	if req.Agent == "" {
		req.Agent = agentFromPath(req.Against)
	}
	if req.Agent == "" {
		req.Agent = agentFromPath(req.Transcript)
	}
	return req, nil
}

// agentFromPath returns the <agent> of a path under replaydata/agents/<agent>/,
// or "" when the path is not under one.
func agentFromPath(p string) string {
	parts := strings.Split(filepath.ToSlash(p), "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == "replaydata" && parts[i+1] == "agents" {
			return parts[i+2]
		}
	}
	return ""
}

// shapeReport is the whole answer, in both renderings.
type shapeReport struct {
	Agent               string `json:"agent"`
	Transcript          string `json:"transcript"`
	Mode                string `json:"mode"`
	Baseline            string `json:"baseline"`
	BaselineTranscripts int    `json:"baseline_transcripts"`
	Status              string `json:"status"`
	Reason              string `json:"reason,omitempty"`
	shape.Diff
}

const (
	shapeUnchanged = "unchanged"
	shapeChanged   = "changed"
)

func (req shapeRequest) compare() shapeReport {
	r := shapeReport{Agent: req.Agent, Mode: "recording", Baseline: req.Against}
	if req.Corpus != "" {
		r.Mode, r.Baseline = "corpus", req.Corpus
	}
	if req.Agent == "" {
		return r.refused(&shape.Error{Status: shape.StatusUnsupported,
			Reason: "cannot tell the agent from the paths (not under replaydata/agents/<agent>/); pass --agent"})
	}
	transcript, err := shape.RecordingTranscript(req.Transcript)
	if err != nil {
		return r.refused(err)
	}
	r.Transcript = transcript
	got, err := shape.Take(transcript, req.Agent)
	if err != nil {
		return r.refused(err)
	}
	base, mode, err := req.baseline(&r)
	if err != nil {
		return r.refused(err)
	}
	r.BaselineTranscripts = base.Transcripts
	r.Diff = shape.Compare(got, base, mode)
	r.Status = shapeUnchanged
	if r.Diff.Changed() {
		r.Status = shapeChanged
	}
	return r
}

func (req shapeRequest) baseline(r *shapeReport) (*shape.Census, shape.Mode, error) {
	if req.Corpus != "" {
		c, err := shape.TakeCorpus(req.RepoRoot, req.Corpus)
		return c, shape.AgainstCorpus, err
	}
	path, err := shape.RecordingTranscript(req.Against)
	if err != nil {
		return nil, 0, err
	}
	r.Baseline = path
	c, err := shape.Take(path, req.Agent)
	return c, shape.AgainstRecording, err
}

func (r shapeReport) refused(err error) shapeReport {
	var se *shape.Error
	if errors.As(err, &se) {
		r.Status, r.Reason = se.Status, se.Reason
		return r
	}
	r.Status, r.Reason = shape.StatusUnreadable, err.Error()
	return r
}

func emitShape(r shapeReport, asJSON bool, stdout, stderr io.Writer) int {
	code := exitOK
	switch r.Status {
	case shapeChanged:
		code = exitFail
	case shapeUnchanged:
	default:
		code = exitUsage
		fmt.Fprintf(stderr, "of shape: %s: %s\n", r.Status, r.Reason)
	}
	if asJSON {
		if err := writeJSON(stdout, r); err != nil {
			fmt.Fprintf(stderr, "of shape: encode: %v\n", err)
			return exitUsage
		}
		return code
	}
	if code != exitUsage {
		printShapeText(stdout, r)
	}
	return code
}

func printShapeText(w io.Writer, r shapeReport) {
	baseline := r.Baseline
	if r.Mode == "corpus" {
		baseline = fmt.Sprintf("the %s corpus (%d transcripts)", r.Baseline, r.BaselineTranscripts)
	}
	fmt.Fprintf(w, "%s: %s — %s against %s\n", r.Agent, r.Status, r.Transcript, baseline)
	for _, row := range []struct {
		label string
		c     shape.Change
	}{
		{"record type", r.RecordTypes},
		{"key path", r.KeyPaths},
		{"tool name", r.ToolNames},
	} {
		for _, v := range row.c.Added {
			fmt.Fprintf(w, "  + %-12s %s\n", row.label, v)
		}
		for _, v := range row.c.Removed {
			fmt.Fprintf(w, "  - %-12s %s\n", row.label, v)
		}
	}
}

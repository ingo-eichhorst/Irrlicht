// Package claudeusage reads the weekly limits that a Claude plan has for single
// models, by asking the user's own Claude Code (issue #2410).
//
// Claude Code has the login and talks to Anthropic: Irrlicht reads no credential and
// sends no request. Program implements outbound.AccountQuotaTransport, so a run goes
// through the one AccountPoller like every other account reading.
package claudeusage

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"irrlicht/core/ports/outbound"
)

// DestinationKey names the one thing Program does, where another transport has the
// key of a reviewed address.
const DestinationKey = "claude-model-limits"

// Args is the whole command line after the program. Claude Code then waits for
// messages on its standard input and does nothing by itself: with no settings loaded
// it runs none of the user's hooks, and it saves no session. Measured with 2.1.358 on
// 2027-01-02, with hooks in the settings file of the run's folder: none ran, and no
// transcript and no project entry was left.
//
// The session scanner leaves a run out by exactly these arguments
// (claudecode.IsInfraArgv).
func Args() []string {
	return []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--no-session-persistence", "--setting-sources", "", "--strict-mcp-config", "--tools", ""}
}

// question is the one message Irrlicht sends. It is a control request and no prompt.
// skip_behaviors leaves out a part that Claude Code would read the transcripts of the
// last seven days for. The greeting that Anthropic's own SDK sends first is not
// needed (2.1.358), and its answer names the account, so it is left out.
const question = `{"type":"control_request","request_id":"` + questionID + `","request":{"subtype":"get_usage","skip_behaviors":true}}` + "\n"

const questionID = "irrlicht-usage"

const (
	// runTimeout bounds one run, from the start of claude to its end. Claude Code
	// 2.1.358 took 0.5 to 0.7 s in four runs on 2027-01-02; the rest is room for a
	// slow network.
	runTimeout = 20 * time.Second
	// endGrace is how long a claude that was told to end has before it is killed.
	endGrace = 2 * time.Second
	// maxOutputBytes bounds what is read of one run. The measured answer has 3364
	// bytes.
	maxOutputBytes = 256 << 10
)

// programPath is the PATH claude gets, with the folder that claude itself is in after
// it, because an npm install of it can be a script that starts the node beside it. It
// never gets the daemon's PATH, which others can set.
const programPath = "/usr/bin:/bin:/usr/sbin:/sbin:/usr/local/bin:/opt/homebrew/bin"

// passedOn are the variables claude gets from the daemon's environment when they are
// set: what it needs to find its login, its language and the way to the network.
// Everything else stays behind, an API key among it: with one, claude would report on
// that key and not on the subscription.
var passedOn = []string{
	"HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "LC_ALL",
	"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR",
	"DBUS_SESSION_BUS_ADDRESS",
	"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
	"http_proxy", "https_proxy", "all_proxy", "no_proxy",
}

// quiet keeps a run to what it is for. The user's own choice about telemetry may be
// in the settings that are not loaded, so a run never sends any.
var quiet = []string{"DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1"}

// configDirVariable tells claude which folder its login and settings are in.
const configDirVariable = "CLAUDE_CONFIG_DIR"

// Program asks one Claude Code login. It implements outbound.AccountQuotaTransport. A
// Program without Find finds nothing, so a test that forgets it does not run the real
// claude.
type Program struct {
	// Find returns claude's absolute path.
	Find func() (string, error)
	// ConfigDir is the folder with the login, or "" for Claude Code's default. It must
	// not be the default spelled out: claude keeps the login of a folder that is named
	// to it in another place.
	ConfigDir string
	// WorkDir is the folder claude is started in. It is Irrlicht's own and empty,
	// because claude takes its working directory for a project.
	WorkDir string
	// Timeout replaces runTimeout when it is set.
	Timeout time.Duration
}

var (
	errNotRun   = errors.New("claude could not be run")
	errNoAnswer = errors.New("claude ended without an answer")
	errTooLong  = errors.New("claude wrote more than an answer can have")
	// errRefused: an older Claude Code answers "Unsupported control request subtype".
	errRefused = errors.New("claude refused the request: this version does not know it")
)

// Fetch runs claude once and returns what Keep keeps of its answer, so nothing else of
// it reaches the poller's cache. What claude writes to standard error is not
// collected, and no error repeats anything claude printed.
func (p Program) Fetch(ctx context.Context, req outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
	if req.DestinationKey != DestinationKey {
		return failed(outbound.QuotaFailureUnknownDestination, "")
	}
	if p.Find == nil {
		return failed(outbound.QuotaFailureProvider, errNoClaude.Error())
	}
	claude, err := p.Find()
	if err != nil {
		return failed(outbound.QuotaFailureProvider, errNoClaude.Error())
	}
	if p.WorkDir == "" || os.MkdirAll(p.WorkDir, 0o700) != nil {
		return failed(outbound.QuotaFailureProvider, "there is no folder to run claude in")
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = runTimeout
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	answer, err := p.run(bounded, claude)
	if err != nil {
		return failed(runFailure(ctx, bounded, err))
	}
	body, err := Keep(answer)
	if err != nil {
		return failed(outbound.QuotaFailureProvider, err.Error())
	}
	return outbound.AccountQuotaResponse{StatusCode: 200, Body: body}, nil
}

// run starts claude, asks it, and waits until it has ended. An answer is complete when
// its line is, so how claude ends afterwards does not change it. Without an answer
// there is nothing more to wait for, and claude is told to end at once.
func (p Program) run(ctx context.Context, claude string) (json.RawMessage, error) {
	ctx, end := context.WithCancel(ctx)
	defer end()
	cmd := p.command(ctx, claude)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, errNotRun
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errNotRun
	}
	if err := cmd.Start(); err != nil {
		return nil, errNotRun
	}
	// A process that claude started and that left its group can hold the output open
	// after claude is gone. Closing our end stops the read all the same.
	stop := context.AfterFunc(ctx, func() { _ = out.Close() })
	defer stop()
	answer, err := ask(in, out)
	if err != nil {
		end()
	}
	// The end of its input is what ends claude. It is not killed after a good answer,
	// because it may still be writing its own files.
	_ = in.Close()
	_ = cmd.Wait()
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // what claude started and left behind
	return answer, err
}

// command is the run, as the leader of a session of its own. So it has no terminal to
// ask in, and at the time limit everything it started is told to end with it, and is
// killed after endGrace.
func (p Program) command(ctx context.Context, claude string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, claude, Args()...)
	cmd.Dir = p.WorkDir
	cmd.Env = p.environment(filepath.Dir(claude), os.Environ())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = endGrace
	return cmd
}

// environment is the part of env that claude gets, which is in folder, and what
// Irrlicht sets.
func (p Program) environment(folder string, env []string) []string {
	kept := append([]string{"PATH=" + programPath + ":" + folder}, quiet...)
	if p.ConfigDir != "" {
		kept = append(kept, configDirVariable+"="+p.ConfigDir)
	}
	for _, entry := range env {
		if name, _, _ := strings.Cut(entry, "="); slices.Contains(passedOn, name) {
			kept = append(kept, entry)
		}
	}
	return kept
}

// ask sends the question and returns the body of the answer to it. Other lines are
// passed over unread. It reads at most one byte more than maxOutputBytes.
func ask(in io.Writer, out io.Reader) (json.RawMessage, error) {
	if _, err := io.WriteString(in, question); err != nil {
		return nil, errNoAnswer
	}
	lines, left := bufio.NewReader(io.LimitReader(out, maxOutputBytes+1)), maxOutputBytes
	for {
		line, err := lines.ReadBytes('\n')
		if left -= len(line); left < 0 {
			return nil, errTooLong
		}
		if err != nil {
			return nil, errNoAnswer
		}
		var reply struct {
			Type     string `json:"type"`
			Response struct {
				Subtype   string          `json:"subtype"`
				RequestID string          `json:"request_id"`
				Response  json.RawMessage `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal(line, &reply) != nil || reply.Type != "control_response" || reply.Response.RequestID != questionID {
			continue
		}
		if reply.Response.Subtype != "success" {
			return nil, errRefused
		}
		return reply.Response.Response, nil
	}
}

// runFailure classifies a run that gave no answer. caller is the poller's context,
// which a revoke cancels; bounded is that one with the time limit.
func runFailure(caller, bounded context.Context, err error) (outbound.QuotaFailureReason, string) {
	switch {
	case caller.Err() != nil:
		return outbound.QuotaFailureNetwork, "the run of claude was cancelled"
	case errors.Is(err, errTooLong):
		return outbound.QuotaFailureResponseTooLarge, err.Error()
	case errors.Is(err, errNoAnswer) && errors.Is(bounded.Err(), context.DeadlineExceeded):
		return outbound.QuotaFailureTimeout, "claude did not answer in time"
	}
	return outbound.QuotaFailureProvider, err.Error()
}

func failed(reason outbound.QuotaFailureReason, detail string) (outbound.AccountQuotaResponse, error) {
	return outbound.AccountQuotaResponse{}, &outbound.QuotaError{Reason: reason, Detail: detail}
}

// NoCredential is the resolver of a source that needs none: claude has the login, and
// Irrlicht never reads it.
type NoCredential struct{}

// Resolve returns the zero Credential.
func (NoCredential) Resolve(context.Context) (outbound.Credential, error) {
	return outbound.Credential{}, nil
}

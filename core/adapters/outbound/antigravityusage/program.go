// Package antigravityusage reads the plan quota of Google Antigravity by running
// the user's own `agy usage --json` (issue #2366).
//
// It is an account-quota source without a request of its own: agy holds the
// login and talks to Google, so Irrlicht reads no credential and there is no
// destination to dial. Program implements outbound.AccountQuotaTransport all the
// same, so the one AccountPoller decides how often agy runs, as it does for every
// other provider.
package antigravityusage

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"irrlicht/core/pkg/shellout"
	"irrlicht/core/ports/outbound"
)

// DestinationKey names the one thing Program does, where another transport has
// the key of a reviewed address.
const DestinationKey = "agy-usage"

// usageArgs is the whole command line after the program. Without --log-file agy
// writes a log of about 14 KB below ~/.gemini/antigravity-cli/log on each run,
// and that log names the account (agy 1.6.7). It accepts /dev/null.
var usageArgs = []string{"--log-file", os.DevNull, "usage", "--json"}

const (
	// runTimeout bounds one run. agy 1.6.7 answered after 2.0 to 2.8 s in four
	// runs on 2027-01-01; the rest is room for a slow network.
	runTimeout = 20 * time.Second
	// maxAnswerBytes bounds what is kept of the output. The measured answer, with
	// one bucket, has 931 bytes.
	maxAnswerBytes = 64 << 10
)

// systemPath is the PATH agy gets, so that nothing it starts is looked up in a
// folder of the daemon's own PATH.
const systemPath = "/usr/bin:/bin:/usr/sbin:/sbin"

// passedOn are the variables agy gets from the daemon's environment when they are
// set: what it needs to find its login, its language and the way to the network.
// Everything else stays behind, an API key among it: with one, agy could report
// on another account than the one it is logged in to.
var passedOn = []string{
	"HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "LC_ALL",
	"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR",
	"DBUS_SESSION_BUS_ADDRESS",
	"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
	"http_proxy", "https_proxy", "all_proxy", "no_proxy",
}

// noUpdate keeps a run from updating agy. agy does that in the background of an
// ordinary run, and its log says that this variable stops it (agy 1.6.7).
const noUpdate = "AGY_CLI_DISABLE_AUTO_UPDATE=true"

// Program runs `agy usage --json`. It implements outbound.AccountQuotaTransport.
// A Program without Find finds nothing, so a test that forgets it does not run
// the real agy.
type Program struct {
	// Find returns agy's absolute path.
	Find func() (string, error)
	// Timeout replaces runTimeout when it is set.
	Timeout time.Duration
}

// Fetch runs agy once and returns the part of its answer that Redact keeps, so
// nothing else of it reaches the poller's cache. What agy writes to standard
// error is not collected, and no error repeats anything agy printed.
func (p Program) Fetch(ctx context.Context, req outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
	if req.DestinationKey != DestinationKey {
		return failed(outbound.QuotaFailureUnknownDestination, "")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return failed(outbound.QuotaFailureProvider, "there is no home folder to run agy in")
	}
	if p.Find == nil {
		return failed(outbound.QuotaFailureProvider, errNoAgy.Error())
	}
	agy, err := p.Find()
	if err != nil {
		return failed(outbound.QuotaFailureProvider, errNoAgy.Error())
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = runTimeout
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out := &shellout.CappedBuffer{Limit: maxAnswerBytes}
	if err := command(bounded, agy, home, out).Run(); err != nil {
		return failed(runFailure(ctx, bounded, err))
	}
	if out.Overflowed() {
		return failed(outbound.QuotaFailureResponseTooLarge, "")
	}
	body, err := Redact(out.Bytes())
	if err != nil {
		return failed(outbound.QuotaFailureProvider, err.Error())
	}
	return outbound.AccountQuotaResponse{StatusCode: 200, Body: body}, nil
}

// command is the run: in the home folder, because agy takes its working directory
// for a workspace, with nothing on standard input, and as the leader of a session
// of its own. So it has no terminal to ask in, and at the time limit everything it
// started ends with it.
func command(ctx context.Context, agy, home string, out *shellout.CappedBuffer) *exec.Cmd {
	cmd := exec.CommandContext(ctx, agy, usageArgs...)
	cmd.Dir = home
	cmd.Env = environment(os.Environ())
	cmd.Stdout = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = shellout.WaitDelay
	return cmd
}

// environment is the part of env that agy gets, plus systemPath and noUpdate.
func environment(env []string) []string {
	kept := []string{"PATH=" + systemPath, noUpdate}
	for _, entry := range env {
		if name, _, _ := strings.Cut(entry, "="); slices.Contains(passedOn, name) {
			kept = append(kept, entry)
		}
	}
	return kept
}

// runFailure classifies a run that gave no answer. caller is the poller's
// context, which a revoke cancels; bounded is that one with the time limit.
func runFailure(caller, bounded context.Context, err error) (outbound.QuotaFailureReason, string) {
	switch {
	case caller.Err() != nil:
		return outbound.QuotaFailureNetwork, "the run of agy was cancelled"
	case errors.Is(bounded.Err(), context.DeadlineExceeded):
		return outbound.QuotaFailureTimeout, "agy did not answer in time"
	case shellout.Answered(err):
		return outbound.QuotaFailureProvider, "agy gave no usage: it is not signed in, or it is too old to have `agy usage`"
	}
	return outbound.QuotaFailureProvider, "agy could not be run"
}

func failed(reason outbound.QuotaFailureReason, detail string) (outbound.AccountQuotaResponse, error) {
	return outbound.AccountQuotaResponse{}, &outbound.QuotaError{Reason: reason, Detail: detail}
}

// NoCredential is the resolver of a source that needs none: agy has the login,
// and Irrlicht never reads it.
type NoCredential struct{}

// Resolve returns the zero Credential.
func (NoCredential) Resolve(context.Context) (outbound.Credential, error) {
	return outbound.Credential{}, nil
}

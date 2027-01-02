// Package codexresets reads how many limit resets a Codex subscription has open by
// running the user's own `codex app-server` (issue #2380).
//
// codex holds the login and talks to OpenAI: Irrlicht reads no credential and sends
// no request. Program implements outbound.AccountQuotaTransport, so the one
// AccountPoller decides how often codex runs.
//
// It can only read. What Irrlicht can send is the closed list in messages.go, and the
// method that uses a reset is not named anywhere in the product
// (TestNoProductCodeNamesTheMethodThatUsesAReset).
package codexresets

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"irrlicht/core/adapters/outbound/agentcli"
	"irrlicht/core/pkg/pathutil"
	"irrlicht/core/ports/outbound"
)

// DestinationKey names the one thing Program does, where another transport has the
// key of a reviewed address.
const DestinationKey = "codex-limit-resets"

// appServerArgs is the whole command line after the program. Without an option the
// app-server talks over its standard input and output, and ends when the input does.
var appServerArgs = []string{"app-server"}

const (
	// runTimeout bounds one run, from the start of codex to its end. The live probe of
	// codex 0.180.0 took 1.5 s with one read; the rest is room for a slow network.
	runTimeout = 20 * time.Second
	// maxOutputBytes bounds what is read of the output of one run. The answers that
	// Codex's own tests have are below 2 KB.
	maxOutputBytes = 256 << 10
)

// programPath is the PATH codex gets: the folders it is looked for in, because npm's
// codex is a script that starts the node beside it.
var programPath = pathutil.TrustedPath()

// homeVariable tells codex which folder its login is in.
const homeVariable = "CODEX_HOME"

// Program runs `codex app-server` for one read. It implements
// outbound.AccountQuotaTransport. A Program without Find finds nothing, so a test
// that forgets it does not run the real codex.
type Program struct {
	// Find returns codex's absolute path.
	Find func() (string, error)
	// Home is the folder with the login of Account. The caller has checked that it
	// has one: codex creates its files in a folder that is empty.
	Home string
	// Account is the ChatGPT account the answer must be about.
	Account string
	// Timeout replaces runTimeout when it is set.
	Timeout time.Duration
}

// Fetch runs codex once and returns what is kept of its answer, so nothing else of it
// reaches the poller's cache. What codex writes to standard error is not collected,
// and no error repeats anything codex printed.
func (p Program) Fetch(ctx context.Context, req outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
	if req.DestinationKey != DestinationKey {
		return agentcli.Failed(outbound.QuotaFailureUnknownDestination, "")
	}
	if p.Home == "" || p.Account == "" {
		return agentcli.Failed(outbound.QuotaFailureProvider, "there is no ChatGPT login to ask about")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return agentcli.Failed(outbound.QuotaFailureProvider, "there is no home folder to run codex in")
	}
	if p.Find == nil {
		return agentcli.Failed(outbound.QuotaFailureProvider, errNoCodex.Error())
	}
	codex, err := p.Find()
	if err != nil {
		return agentcli.Failed(outbound.QuotaFailureProvider, errNoCodex.Error())
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = runTimeout
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	kept, err := p.run(bounded, codex, home)
	if err != nil {
		return agentcli.Failed(runFailure(ctx, bounded, err))
	}
	body, err := json.Marshal(keptJSON{Resets: kept})
	if err != nil {
		return agentcli.Failed(outbound.QuotaFailureInternal, "")
	}
	return outbound.AccountQuotaResponse{StatusCode: 200, Body: body}, nil
}

// run starts codex, asks it, and waits until it has ended. An answer is complete when
// its line is, so how codex ends afterwards does not change it. Without an answer
// there is nothing more to wait for, and codex is ended at once.
func (p Program) run(ctx context.Context, codex, home string) (keptResetsJSON, error) {
	ctx, end := context.WithCancel(ctx)
	defer end()
	env := agentcli.Environment(os.Environ(), programPath, homeVariable+"="+p.Home)
	cmd := agentcli.Command(ctx, codex, home, env, appServerArgs...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return keptResetsJSON{}, errNotRun
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return keptResetsJSON{}, errNotRun
	}
	if err := cmd.Start(); err != nil {
		return keptResetsJSON{}, errNotRun
	}
	// A process that codex started and that left its group can hold the output open
	// after codex is gone. Closing our end stops the read all the same.
	stop := context.AfterFunc(ctx, func() { _ = out.Close() })
	defer stop()
	kept, err := newTalk(in, out).resets(p.Account)
	if err != nil {
		end()
	}
	_ = in.Close()
	_ = cmd.Wait()
	return kept, err
}

// runFailure classifies a run that gave no answer. caller is the poller's context,
// which a revoke cancels; bounded is that one with the time limit.
func runFailure(caller, bounded context.Context, err error) (outbound.QuotaFailureReason, string) {
	switch {
	case caller.Err() != nil:
		return outbound.QuotaFailureNetwork, "the run of codex was cancelled"
	case errors.Is(err, errTooLong):
		return outbound.QuotaFailureResponseTooLarge, ""
	case errors.Is(err, errNoAnswer) && errors.Is(bounded.Err(), context.DeadlineExceeded):
		return outbound.QuotaFailureTimeout, "codex did not answer in time"
	}
	return outbound.QuotaFailureProvider, err.Error()
}

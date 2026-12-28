package desktopdriver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const pollInterval = 100 * time.Millisecond

const (
	maxProcessCensusBytes = 4 * 1024 * 1024
	maxProcessCensusRows  = 100_000
)

// claudeConfigDir is the directory under the home directory that Claude Code
// keeps its configuration, plugins, skills and transcripts in.
const claudeConfigDir = ".claude"

var errTranscriptPending = errors.New("Claude transcript has not appeared")

type LiveOptions struct {
	Home               string
	HelperPath         string
	DaemonAddress      string
	RecordingDirectory string
	IrrlichtVersion    string
	DesktopSupportRoot string
	ClaudeProjectsRoot string
	ConfigurationRoots []string
	// EvidenceDir is where a failure may leave a diagnostic behind. It is the
	// same directory RunRequest.EvidenceDir names; empty means "write nothing".
	EvidenceDir string
}

type LiveRuntime struct {
	options LiveOptions
	helper  helperClient
	// workspace is the composer WaitComposer verified. Submit re-resolves
	// against it rather than against a caller-supplied value.
	workspace string
	// evidenceDir is where a refused archive leaves the accessibility tree.
	evidenceDir string
	// toolsExpected records that this run drives a RECIPE, whose steps are
	// declared, rather than a bare prompt. It relaxes the no-tool evidence rule
	// to the form that rule was written for. See validateTranscriptToolUse.
	toolsExpected bool
	// environment is what the composer showed when WaitComposer verified it.
	// It is captured then because it cannot be read later: a Desktop turn
	// replaces its own composer with the session it created.
	environment EnvironmentEvidence
	// turn counts how many turns Submit has actually sent. recordingHasStateSequence
	// rescans the whole recording from the start on every call and has no cursor of
	// its own, so stateObserved uses this to build a CUMULATIVE expectation — turn
	// N's wait requires N-1 complete working->ready cycles before it — so a later
	// turn's wait can only be satisfied by matching strictly further into the
	// recording than any earlier turn's own transitions. See stateObserved.
	turn            int
	processes       map[string]int
	processEvidence map[string]ProcessEvidence
	processBaseline map[int]struct{}
	stepLog         string
	httpClient      *http.Client
	registryByID    map[string]RegistrySession
	deepLinkOpened  bool
	openDeepLink    func(context.Context, string) error
	frontDesktop    func(context.Context) error
	// foreignTrustPrompt records that a workspace trust sheet was ALREADY open
	// when CaptureBaseline ran, before this driver opened anything. Only such a
	// prompt is someone else's; one that appears afterwards is the driver's own.
	foreignTrustPrompt bool
	processExists      func(int) (bool, error)
	listProcesses      func(context.Context) (map[int]struct{}, error)
	observeProcess     func(context.Context, int) (string, error)
	// desktopPID and readDesktopEnvironment are the seam for the
	// contamination guard. See live_contamination.go.
	desktopPID             func(context.Context) (int, error)
	readDesktopEnvironment desktopEnvironmentReader
}

func NewLiveRuntime(options LiveOptions, stepLog string) (*LiveRuntime, error) {
	if options.Home == "" || !filepath.IsAbs(options.Home) {
		return nil, errors.New("an absolute home directory is required")
	}
	if options.HelperPath == "" || !filepath.IsAbs(options.HelperPath) {
		return nil, errors.New("an absolute Desktop helper path is required")
	}
	if options.DaemonAddress == "" || options.RecordingDirectory == "" {
		return nil, errors.New("daemon address and recording directory are required")
	}
	if options.DesktopSupportRoot == "" {
		options.DesktopSupportRoot = filepath.Join(options.Home, "Library", "Application Support", "Claude")
	}
	if options.ClaudeProjectsRoot == "" {
		options.ClaudeProjectsRoot = filepath.Join(options.Home, claudeConfigDir, "projects")
	}
	if len(options.ConfigurationRoots) == 0 {
		options.ConfigurationRoots = defaultConfigurationRoots(options.Home, options.DesktopSupportRoot)
	}
	return &LiveRuntime{
		options: options, helper: helperClient{path: options.HelperPath},
		evidenceDir: options.EvidenceDir,
		processes:   map[string]int{}, processEvidence: map[string]ProcessEvidence{}, stepLog: stepLog,
		httpClient:             &http.Client{Timeout: 2 * time.Second},
		registryByID:           map[string]RegistrySession{},
		openDeepLink:           openOfficialDesktopURL,
		frontDesktop:           activateDesktop,
		processExists:          liveProcessExists,
		listProcesses:          readProcessCensus,
		observeProcess:         processCommand,
		desktopPID:             desktopProcessID,
		readDesktopEnvironment: readProcessEnvironment,
	}, nil
}

// requireCleanDesktopEnvironment refuses a run against a Claude Desktop that
// carries the driving session's environment. Placed in Preflight because the
// whole point is to refuse BEFORE the run opens a session and spends its budget.
func (runtime *LiveRuntime) requireCleanDesktopEnvironment(ctx context.Context) error {
	pid, err := runtime.desktopPID(ctx)
	if err != nil {
		return fmt.Errorf("cannot check whether Claude Desktop carries this session's environment: %w", err)
	}
	return requireUncontaminatedDesktop(ctx, pid, runtime.readDesktopEnvironment)
}

func defaultConfigurationRoots(home, desktopRoot string) []string {
	return []string{
		filepath.Join(desktopRoot, "claude_desktop_config.json"),
		// config.json is guarded by verifyNoKeyLosses, not by digest: it holds
		// token caches, allowlist timestamps and window layout that Claude
		// Desktop rewrites on its own schedule.
		filepath.Join(desktopRoot, "cowork-enabled-cli-ops.json"),
		// extensions-blocklist.json is guarded by verifyBlocklistEntries, not
		// by digest. Its whole body is `{"entries":[...],"lastUpdated":...,
		// "url":...}` — a fetch result plus a clock read that Claude Desktop
		// refreshes on its own schedule. Measured 2026-09-07: cell 2-12 drove
		// its turn, ran /compact and was failed at cleanup by
		// `app-wide Desktop configuration changed: ... at
		// ".../extensions-blocklist.json"` — the app had refetched it mid-run
		// and stamped a new lastUpdated, with `entries` still empty. Digesting
		// it fails on somebody else's refresh; the entries are what a run must
		// never remove.
		// ~/.claude.json is deliberately NOT here. It belongs to the Claude
		// Code CLI, which rewrites caches, counters and per-project entries
		// whenever any session on the machine acts — and a recording machine
		// has one running by definition. verifyUserProjectEntries guards it
		// structurally instead, for the losses the driver could actually cause.
		filepath.Join(home, claudeConfigDir, "plugins"),
		filepath.Join(home, claudeConfigDir, "skills"),
	}
}

func (runtime *LiveRuntime) Preflight(ctx context.Context) (Versions, error) {
	info, err := os.Stat(runtime.options.HelperPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return Versions{}, fmt.Errorf("Desktop helper is not executable at %q", runtime.options.HelperPath)
	}
	status, err := runtime.helper.preflight(ctx)
	if err != nil {
		return Versions{}, err
	}
	// Before anything else this run does: refuse a Claude Desktop that carries
	// the driving session's environment. See live_contamination.go.
	if err := runtime.requireCleanDesktopEnvironment(ctx); err != nil {
		return Versions{}, err
	}
	return validateVersions(status, runtime.options.IrrlichtVersion)
}

func validateVersions(status helperStatus, irrlichtVersion string) (Versions, error) {
	if status.BundleIdentifier != desktopBundleID {
		return Versions{}, fmt.Errorf("Desktop bundle ID is %q, want %q", status.BundleIdentifier, desktopBundleID)
	}
	if status.DesktopVersion != supportedDesktopVersion {
		return Versions{}, fmt.Errorf(
			"Desktop version %q has no verified control catalog; supported version is %q",
			status.DesktopVersion,
			supportedDesktopVersion,
		)
	}
	if status.BundledClaudeCodeVersion != supportedClaudeCodeVersion {
		return Versions{}, fmt.Errorf(
			"bundled Claude Code version %q is not the verified version %q",
			status.BundledClaudeCodeVersion,
			supportedClaudeCodeVersion,
		)
	}
	if irrlichtVersion == "" {
		return Versions{}, errors.New("Irrlicht version must be available")
	}
	return Versions{
		DesktopApp: status.DesktopVersion,
		ClaudeCode: status.BundledClaudeCodeVersion,
		Irrlicht:   irrlichtVersion,
	}, nil
}

func (runtime *LiveRuntime) CaptureBaseline(ctx context.Context) (Baseline, error) {
	sessions, files, err := runtime.readRegistry()
	if err != nil {
		return Baseline{}, err
	}
	config, err := CaptureTreeSnapshot(runtime.options.ConfigurationRoots)
	if err != nil {
		return Baseline{}, err
	}
	userConfigPath := filepath.Join(runtime.options.Home, ".claude.json")
	userConfig, err := os.ReadFile(userConfigPath)
	if err != nil && !os.IsNotExist(err) {
		return Baseline{}, fmt.Errorf("read the Claude Code configuration baseline: %w", err)
	}
	desktopConfig, err := os.ReadFile(filepath.Join(runtime.options.DesktopSupportRoot, "config.json"))
	if err != nil && !os.IsNotExist(err) {
		return Baseline{}, fmt.Errorf("read the Desktop configuration baseline: %w", err)
	}
	desktopBlocklist, err := os.ReadFile(runtime.desktopBlocklistPath())
	if err != nil && !os.IsNotExist(err) {
		return Baseline{}, fmt.Errorf("read the Desktop extensions blocklist baseline: %w", err)
	}
	processes, err := runtime.listProcesses(ctx)
	if err != nil {
		return Baseline{}, fmt.Errorf("capture process baseline: %w", err)
	}
	runtime.processBaseline = processes
	// Is a workspace trust sheet already up? The accessibility tree never names
	// the folder it asks about, so this is the only moment the driver can tell
	// a foreign prompt from the one its own deep link is about to raise.
	// An unreadable tree here must not read as "no prompt": that is the
	// permissive answer, so it is an error.
	elements, inspectErr := runtime.helper.inspect(ctx)
	if inspectErr != nil {
		return Baseline{}, fmt.Errorf("capture Desktop trust-prompt baseline: %w", inspectErr)
	}
	_, runtime.foreignTrustPrompt = trustPromptButton(elements)
	ids := make(map[string]struct{}, len(sessions))
	for _, session := range sessions {
		ids[session.SessionID] = struct{}{}
	}
	return Baseline{
		SessionIDs: ids, Files: files, Config: config, Processes: processes,
		UserConfig: userConfig, UserConfigPath: userConfigPath,
		DesktopConfig: desktopConfig, DesktopBlocklist: desktopBlocklist,
	}, nil
}

func (runtime *LiveRuntime) desktopBlocklistPath() string {
	return filepath.Join(runtime.options.DesktopSupportRoot, "extensions-blocklist.json")
}

func (runtime *LiveRuntime) OpenComposer(ctx context.Context, workspace string) error {
	info, err := os.Stat(workspace)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("requested Desktop workspace is not a directory: %q", workspace)
	}
	values := url.Values{}
	values.Set("folder", workspace)
	deepLink := "claude://code/new?" + values.Encode()
	// The route can reach Desktop before /usr/bin/open reports an error. Mark
	// the ownership window first so deferred cleanup still searches for it.
	runtime.deepLinkOpened = true
	if err := runtime.openDeepLink(ctx, deepLink); err != nil {
		return err
	}
	return nil
}

// front brings Claude Desktop forward through the runtime's own seam, so a
// test can observe the call without launching anything.
func (runtime *LiveRuntime) front(ctx context.Context) error {
	if runtime.frontDesktop == nil {
		return nil
	}
	return runtime.frontDesktop(ctx)
}

// activateDesktop brings Claude Desktop to the front.
//
// This is not cosmetic. Measured on 1.46388.4: with Desktop frontmost the
// composer is present continuously from t=9s to t=35s; the moment focus moves
// to another app it leaves the accessibility tree and does not come back on its
// own. Every composer timeout on this branch was that — the wait polling an app
// that had been backgrounded, reporting "control is missing at stable path"
// for a composer that was no longer being exposed. The helper also refuses to
// click unless Desktop is frontmost, so the trust prompt needs this too.
func activateDesktop(ctx context.Context) error {
	command := exec.CommandContext(ctx, "/usr/bin/open", "-a", "Claude")
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("bring Claude Desktop to the front: %w (%s)", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func openOfficialDesktopURL(ctx context.Context, deepLink string) error {
	command := exec.CommandContext(ctx, "/usr/bin/open", deepLink)
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("open official Desktop deep link: %w (%s)", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func (runtime *LiveRuntime) WaitComposer(ctx context.Context, workspace string) error {
	controls, err := waitForComposerControls(
		ctx, workspace, runtime.helper.inspect, runtime.helper.probe, runtime.helper.click,
		runtime.RecordStep, runtime.front, runtime.foreignTrustPrompt)
	if err == nil {
		runtime.workspace = workspace
		// Read the environment now. It is unreadable after the turn.
		runtime.environment = EnvironmentEvidence{
			SelectedEnvironment: controls["environment"].Title,
			RequestedWorkspace:  workspace,
			Project:             controls["project"].Title,
		}
	}
	return err
}

func waitForComposerControls(
	ctx context.Context,
	workspace string,
	inspect func(context.Context) ([]helperElement, error),
	probe func(context.Context, map[string]helperSelector) error,
	click func(context.Context, helperSelector, helperPostcondition) error,
	recordStep func(string),
	activate func(context.Context) error,
	foreignPrompt bool,
) (map[string]helperSelector, error) {
	var controls map[string]helperSelector
	var lastMismatch error
	trusted := false
	err := poll(ctx, "verified Desktop composer controls", func() (bool, error) {
		// Front FIRST, every tick. Desktop stops exposing the composer when it
		// is backgrounded, and anything on the operator's machine can take
		// focus mid-run — an editor reacting to a file write is enough.
		if activateErr := activate(ctx); activateErr != nil {
			// Do NOT overwrite a composer observation with this. At the
			// deadline the step context kills the activation, so the last thing
			// recorded became "bring Claude Desktop to the front: signal:
			// killed" — masking the control mismatch that actually explains the
			// failure. Keep it only when nothing better has been seen.
			if lastMismatch == nil {
				lastMismatch = activateErr
			}
			return false, nil
		}
		elements, err := inspect(ctx)
		if err != nil {
			if fatal := transientHelperError(err); fatal != nil {
				return false, fatal
			}
			lastMismatch = err
			return false, nil
		}
		// Claude Desktop holds a modal trust prompt in front of the composer
		// for a workspace it has not seen, and the driver's staging workspace
		// is new on every run. Answer it ONCE: a second prompt during one
		// composer wait is not this run's own scratch folder being trusted, so
		// it is a stop rather than another click.
		confirm, prompted := trustPromptButton(elements)
		if prompted {
			if foreignPrompt {
				// A sheet that was already up when this wait began is not ours.
				// The tree does not name the folder it asks about, so clicking
				// it would grant persistent trust to a workspace someone else
				// opened — a grant nothing here restores, VerifyBaseline cannot
				// see, and the evidence does not record. Refuse by name.
				return false, fmt.Errorf(
					"a Claude Desktop workspace trust prompt was already open when this run "+
						"captured its baseline, before it asked for %q; refusing to answer a "+
						"prompt this driver did not raise",
					workspace)
			}
			if trusted {
				return false, fmt.Errorf(
					"Claude Desktop raised a second workspace trust prompt while waiting for the composer for %q; refusing to answer it",
					workspace)
			}
			err := click(ctx, confirm, helperPostcondition{
				Selector: confirm, Condition: "absent", TimeoutMilliseconds: 10_000,
			})
			// The guard counts clicks that may have LANDED, not confirmed
			// dismissals. The helper posts the mouse event and only then
			// verifies its postcondition, so on this side "the click failed"
			// and "the click worked but a second queued sheet kept the button
			// present" are the same error. Counting confirmations under-counts
			// exactly the case this guard exists for, and the driver went on to
			// grant trust to a second, different folder and report success.
			//
			// stale_control is the one provably pre-click failure: the helper's
			// hit test refuses before it posts anything (its own guard against
			// clicking the wrong control), and a live 1.46388.4 sheet produces
			// it while animating in. That one is retried; everything else
			// spends the guard.
			if err != nil && isPreClickRefusal(err) {
				lastMismatch = fmt.Errorf("answer Desktop workspace trust prompt: %w", err)
				return false, nil
			}
			trusted = true
			if err != nil {
				// It may have landed. Stop clicking, keep looking: the prompt
				// either clears and the composer check proceeds, or it does not
				// and the branch above refuses the next one by name.
				lastMismatch = fmt.Errorf("answer Desktop workspace trust prompt: %w", err)
				return false, nil
			}
			recordStep("trust-workspace-prompt-answered")
			lastMismatch = errors.New("answered the Desktop workspace trust prompt; waiting for the composer")
			return false, nil
		}
		controls, err = composerControls(elements, workspace, basicTurnControls())
		if err != nil {
			lastMismatch = err
			return false, nil
		}
		if err := probe(ctx, controls); err != nil {
			if fatal := transientHelperError(err); fatal != nil {
				return false, fatal
			}
			lastMismatch = err
			return false, nil
		}
		return true, nil
	})
	if err != nil && lastMismatch != nil {
		return controls, fmt.Errorf(
			"%w; last Desktop composer observation for workspace %q: %v",
			err,
			workspace,
			lastMismatch,
		)
	}
	return controls, err
}

// ComposeSlashCommand types a recipe's "/name args" and accepts it from the
// Desktop command popup, leaving the composer ready for Submit.
func (runtime *LiveRuntime) ComposeSlashCommand(
	ctx context.Context, owned OwnedSession, text string,
) error {
	return composeSlashCommand(ctx, runtime.workspace, owned, text, runtime.front,
		runtime.helper.inspect, runtime.helper.typeText, runtime.helper.keyboard)
}

func (runtime *LiveRuntime) SetPrompt(ctx context.Context, owned OwnedSession, prompt string) error {
	return setPrompt(ctx, runtime.workspace, owned, prompt, runtime.front,
		runtime.helper.inspect, runtime.helper.setValue)
}

// setPrompt re-resolves the prompt on every attempt. Setting a text value is
// idempotent, so a failed value_equals postcondition is safe to retry.
// A later turn also proves that the conversation on screen belongs to the
// session that the run owns before it changes any text.
func setPrompt(
	ctx context.Context,
	workspace string,
	owned OwnedSession,
	prompt string,
	activate func(context.Context) error,
	inspect func(context.Context) ([]helperElement, error),
	setValue func(context.Context, helperSelector, string) error,
) error {
	return retryIdempotentAXFor(ctx, "set the Desktop prompt", submitAttempts, func() error {
		if err := activate(ctx); err != nil {
			return err
		}
		elements, err := inspect(ctx)
		if err != nil {
			return err
		}
		if err := requireOwnedConversationOpen(elements, owned); err != nil {
			return err
		}
		controls, err := composerControls(elements, workspace, []string{controlPrompt})
		if err != nil {
			return err
		}
		return setValue(ctx, controls[controlPrompt], prompt)
	})
}

// requireOwnedConversationOpen proves the conversation on screen is the one
// this run owns, before anything types into its composer. A slot that has not
// sent yet has no session to prove, which is the one case this passes.
func requireOwnedConversationOpen(elements []helperElement, owned OwnedSession) error {
	if owned.Registry.SessionID == "" {
		return nil
	}
	if strings.TrimSpace(owned.Registry.Title) == "" {
		return errors.New("the owned Desktop session has no title for the open-conversation guard")
	}
	if _, err := selectedSessionMenu(elements, owned.Registry.Title); err != nil {
		return fmt.Errorf("prove the owned Desktop conversation is open: %w", err)
	}
	return nil
}

// Submit resolves the send button from a FRESH reading rather than from the
// controls verified before the turn was typed. The send slot only carries the
// "Send" label once the composer holds text; before that the same slot reads
// "Stop" or nothing at all. Resolving it up front made an empty composer look
// like a missing composer.
func (runtime *LiveRuntime) Submit(ctx context.Context) error {
	if err := submitPrompt(
		ctx, runtime.workspace, runtime.front, runtime.helper.inspect, runtime.helper.click,
	); err != nil {
		return err
	}
	// Counted here, where the turn is actually sent, so stateObserved's
	// cumulative expectation always matches how many working->ready cycles
	// this run has genuinely asked Desktop for. See the `turn` field comment.
	// Once per Submit call regardless of how many internal retries it took.
	runtime.turn++
	return nil
}

// submitPrompt clicks Send and then lets the session evidence decide.
//
// The retry loop here is not free the way the others are: every attempt posts a
// real mouse click on Send, so an attempt that runs after an earlier click
// LANDED sends the prompt a second time. Two rules keep that from happening,
// and both come from live runs on 2026-09-06.
//
//  1. A turn already in flight ends the loop. Clicking Send replaces it with a
//     Stop button, so once this function has clicked at all, seeing Stop means
//     the click it made took effect. Without this, cells 2-19 and 2-26 spent
//     every one of their 40 attempts hunting a Send button their own first
//     click had legitimately replaced, and failed runs whose prompt had been
//     sent and whose Claude session existed — the cleanup of both went on to
//     name the session ID the run had supposedly failed to create.
//
//  2. Nothing post-click is retried. `postcondition_failed` already covered
//     "the click landed, only the state it watched for never showed"; since the
//     helper stopped letting a failed post-click tree READ escape as a bare
//     accessibility error, that code also covers "the click landed and the
//     helper could not look". Both mean the same thing here: stop clicking, and
//     let waitForOwned and the Irrlicht state wait — the very next steps — say
//     whether the turn is real.
//
// The first attempt never short-circuits. A Stop button seen before this
// function has clicked anything belongs to something else, and treating it as
// success would report a prompt as sent that was never typed.
func submitPrompt(
	ctx context.Context,
	workspace string,
	activate func(context.Context) error,
	inspect func(context.Context) ([]helperElement, error),
	click func(context.Context, helperSelector, helperPostcondition) error,
) error {
	clicked := false
	return retryTransientAXFor(ctx, "submit the Desktop prompt", submitAttempts, func() error {
		// Front on EVERY attempt. Looking again without doing so is what made
		// live run 25 spend all its retries reading a backgrounded window that
		// carried a sidebar and no composer.
		if err := activate(ctx); err != nil {
			return err
		}
		// Resolve and click inside the retry. Desktop's renderer can swap the
		// composer out between the two, and re-using a selector resolved before
		// that is exactly what fails with a stale control.
		elements, err := inspect(ctx)
		if err != nil {
			return err
		}
		if clicked && turnInFlight(elements) {
			return nil
		}
		controls, err := composerControls(elements, workspace, []string{controlSend})
		if err != nil {
			return fmt.Errorf("resolve the Desktop send button after the prompt was typed: %w", err)
		}
		send := controls[controlSend]
		// Set before the click, not after. The helper refuses a click it cannot
		// hit-test BEFORE posting anything, so counting a refusal as a click is
		// the safe direction to be wrong in: a refused click starts no turn, so
		// no Stop button can appear for rule 1 to misread.
		clicked = true
		err = click(ctx, send, helperPostcondition{
			Selector: stopSelectorFor(send), Condition: "exists", TimeoutMilliseconds: 10_000,
		})
		if err != nil && isMissedPostcondition(err) {
			return nil
		}
		return err
	})
}

// validateArchiveTarget is the final pure ownership guard before any archive
// click. LiveRuntime supplies a fresh registry and accessibility-tree reading.
type archiveTarget struct {
	registry RegistrySession
	menu     helperSelector
}

func (runtime *LiveRuntime) RecordStep(step string) {
	if runtime.stepLog == "" {
		return
	}
	file, err := os.OpenFile(runtime.stepLog, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = fmt.Fprintf(file, "%s\t%s\n", time.Now().UTC().Format(time.RFC3339Nano), step)
}

func poll(ctx context.Context, name string, observe func() (bool, error)) error {
	return pollWithReason(ctx, name, func() (bool, string, error) {
		ready, err := observe()
		return ready, "", err
	})
}

// pollWithReason is poll for an observation that can be unmet for MORE THAN ONE
// reason. The reason its last attempt gave is carried into the deadline error.
//
// Without it every unmet wait reads the same. Cell 2-8 spent 12 minutes on
// `Irrlicht session state working or waiting was not observed before its
// deadline` on 2026-09-07 — a message equally consistent with "no such session",
// "the session exists but Irrlicht has not attributed its launcher yet" and
// "it is in some other state", and the recording had to be read afterwards to
// tell which. Absence of a finding and inability to look must not produce the
// same output.
func pollWithReason(ctx context.Context, name string, observe func() (bool, string, error)) error {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	reason := "nothing was observed at all"
	for {
		ready, why, err := observe()
		if err != nil {
			return fmt.Errorf("observe %s: %w", name, err)
		}
		if ready {
			return nil
		}
		if why != "" {
			reason = why
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s was not observed before its deadline (%s): %w", name, reason, ctx.Err())
		case <-ticker.C:
		}
	}
}

// isPreClickRefusal reports whether a click failed BEFORE the helper posted the
// mouse event, so nothing can have happened in the app. Only stale_control
// qualifies: the helper resolves the control, hit-tests the click point, and
// refuses when the point does not land on it — all before the click.
func isPreClickRefusal(err error) bool {
	return strings.Contains(err.Error(), "stale_control")
}

// axInvalidUIElement is kAXErrorInvalidUIElement. The helper walks the tree
// node by node, so an element that goes away mid-walk — which is what Claude
// Desktop's renderer does while it swaps a view in — fails the whole read with
// this code. It means "look again", not "the composer is wrong": the poll's own
// deadline is what still fails loudly if the tree never settles.
const axInvalidUIElement = "AX error -25202"

// transientAXAttempts bounds how long the driver waits for Claude Desktop's
// renderer to settle. The tree moves while a view swaps in; it does not move
// for ever, and a run that never settles must fail rather than hang.
const transientAXAttempts = 5

const transientAXBackoff = 400 * time.Millisecond

// isPreClickAXFailure reports whether a helper error is one the driver may
// safely retry. Every message listed here is raised BEFORE the helper posts a
// mouse event:
//
//   - stale_control — the helper hit-tests the click point and refuses;
//   - control_missing — nothing matched, so nothing was driven;
//   - AX error -25202 — a READ of the tree failed part way through.
//
// Nothing that might have landed belongs here. Retrying a click that already
// took effect would be a worse bug than the one this exists to fix.
func isPreClickAXFailure(err error) bool {
	message := err.Error()
	return strings.Contains(message, "stale_control") ||
		strings.Contains(message, "control_missing") ||
		strings.Contains(message, axInvalidUIElement) ||
		// "found 0" is this package's own resolution failure, and it means the
		// control is not on screen YET. Live run 22 typed a prompt and looked
		// for Send before Claude Desktop had re-rendered it. "found 2" is NOT
		// here: a genuine ambiguity does not resolve itself by waiting.
		strings.Contains(message, "found 0")
}

// retryTransientAX re-runs an action that resolves AND drives a control. The
// action must re-resolve from a fresh reading each time: the whole reason the
// last attempt failed is that the tree moved.
func retryTransientAX(ctx context.Context, what string, action func() error) error {
	return retryTransientAXFor(ctx, what, transientAXAttempts, action)
}

// submitAttempts is deliberately far larger. Everything else here waits out a
// re-render; submit waits out Claude Desktop taking the whole composer away and
// bringing it back, which is measured in seconds.
const submitAttempts = 40

// isMissedPostcondition reports whether a click landed but the state it was told
// to watch for never appeared. The helper posts the mouse event and only then
// verifies, so this is strictly POST-click. It must never drive a retry: the
// click already took effect.
func isMissedPostcondition(err error) bool {
	return strings.Contains(err.Error(), "postcondition_failed")
}

func retryTransientAXFor(ctx context.Context, what string, attempts int, action func() error) error {
	var err error
	for attempt := 1; attempt <= attempts; attempt++ {
		err = action()
		if err == nil || !isPreClickAXFailure(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w; last accessibility failure: %v", what, ctx.Err(), err)
		case <-time.After(transientAXBackoff):
		}
	}
	return fmt.Errorf(
		"%s: Claude Desktop's accessibility tree kept moving across %d attempts; last failure: %w",
		what, attempts, err)
}

// retryIdempotentAXFor also retries a missed postcondition. This is valid only
// for actions such as setting a text value, where repeating the same action
// cannot duplicate a turn or approve a second dialog.
func retryIdempotentAXFor(ctx context.Context, what string, attempts int, action func() error) error {
	var err error
	for attempt := 1; attempt <= attempts; attempt++ {
		err = action()
		if err == nil || !isIdempotentAXFailure(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w; last accessibility failure: %v", what, ctx.Err(), err)
		case <-time.After(transientAXBackoff):
		}
	}
	return fmt.Errorf(
		"%s: Claude Desktop's accessibility tree did not settle across %d attempts; last failure: %w",
		what, attempts, err)
}

func isIdempotentAXFailure(err error) bool {
	return isPreClickAXFailure(err) || isMissedPostcondition(err)
}

func transientHelperError(err error) error {
	message := err.Error()
	if strings.Contains(message, "control_missing") ||
		strings.Contains(message, "app_not_running") ||
		strings.Contains(message, axInvalidUIElement) {
		return nil
	}
	return err
}

// ExpectTools tells the runtime that this run drives a declared recipe, so a
// tool call in its transcript is what the cell asked for rather than something
// the driver caused.
func (runtime *LiveRuntime) ExpectTools(expected bool) {
	runtime.toolsExpected = expected
}

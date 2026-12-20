package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"irrlicht/core/pkg/pathutil"
	"irrlicht/tools/onboarding-factory/internal/probe"
)

// `of probe <agent>` (#2226) surveys a new agent before its column has
// recordings: phase A runs its CLI through start, prompt, approve, interrupt
// and exit in an isolated HOME and reports what each action wrote and which
// processes it ran; phase B runs each driver primitive once through the
// agent's driver. The create-agent skill reads the report and never runs the
// agent itself. The output is local evidence, like a run bundle, and never
// committed.

type probeRequest struct {
	agent, repoRoot, out string
	cfg                  probe.Config
	argvFlag             string
	skipSmoke, smokeOnly bool
	smokeTimeout         time.Duration
}

func runProbe(args []string, stdout, stderr io.Writer) int {
	req, err := parseProbeRequest(args)
	if err != nil {
		writeCommandError(stderr, "of probe", err)
		return exitUsage
	}
	if !req.smokeOnly {
		if req.cfg.Argv, req.cfg.ArgvSource, err = probeArgv(req.repoRoot, req.agent, req.argvFlag); err != nil {
			fmt.Fprintf(stderr, "of probe: %v\n", err)
			return exitUsage
		}
	}
	out, err := probeOutDir(req.out, req.agent)
	if err != nil {
		fmt.Fprintf(stderr, "of probe: %v\n", err)
		return exitFail
	}

	req.cfg.Log = stderr
	ctx, stop := signal.NotifyContext(context.Background(), probeSignals(signal.Ignored)...)
	defer stop()
	rep := &probe.Report{Schema: probe.Schema, Agent: req.agent, StartedAt: probeNow(), Actions: []probe.Action{}}
	failed := false
	if !req.smokeOnly {
		var runErr error
		rep, runErr = probe.Run(ctx, req.cfg)
		if runErr != nil {
			fmt.Fprintf(stderr, "of probe: %v\n", runErr)
			failed = true
		}
	}
	switch {
	case failed:
		// A probe that could not observe its agent does not go on to drive it.
	case req.skipSmoke:
		rep.Smoke = probe.SkippedSmoke("--skip-smoke")
	default:
		sm, err := probe.RunSmoke(ctx, probe.SmokeConfig{
			RepoRoot: req.repoRoot, Agent: req.agent, Tmux: req.cfg.Tmux,
			Timeout: req.smokeTimeout, PassEnv: req.cfg.PassEnv, Keep: req.cfg.Keep, Log: stderr,
		})
		rep.Smoke = sm
		if err != nil {
			fmt.Fprintf(stderr, "of probe: %v\n", err)
			if rep.Error == "" {
				rep.Error = err.Error()
			}
			failed = true
		}
	}
	rep.EndedAt = probeNow()
	if err := probe.WriteFiles(out, rep); err != nil {
		fmt.Fprintf(stderr, "of probe: write the report: %v\n", err)
		return exitFail
	}
	fmt.Fprintf(stdout, "probe report: %s\n", filepath.Join(out, "probe.md"))
	fmt.Fprintf(stdout, "probe data:   %s\n", filepath.Join(out, "probe.json"))
	if failed {
		return exitFail
	}
	return exitOK
}

// probeSignals are the signals that end a probe as Ctrl-C does, so teardown
// runs and the report is written: SIGHUP among them, which a closed terminal
// or a dropped SSH session sends. A probe started with SIGHUP ignored (nohup)
// keeps it ignored: os/signal's documentation says Notify would otherwise
// install a handler and the signal would no longer be ignored. ignored is
// signal.Ignored; a test passes its own rather than change how this process
// handles SIGHUP.
func probeSignals(ignored func(os.Signal) bool) []os.Signal {
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !ignored(syscall.SIGHUP) {
		sigs = append(sigs, syscall.SIGHUP)
	}
	return sigs
}

func parseProbeRequest(args []string) (probeRequest, error) {
	var req probeRequest
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		req.agent, args = args[0], args[1:]
	}
	fs := newFlagSet("of probe")
	var passEnv prereqFlag
	fs.StringVar(&req.argvFlag, "argv", "", "the agent's launch command, split on whitespace (default: the column's CLI_BIN in precheck.sh)")
	fs.StringVar(&req.cfg.Tmux, "tmux", "", "tmux binary (default: tmux from the system directories, then PATH)")
	fs.StringVar(&req.cfg.Prompt, "prompt", "Run the shell command `echo of-probe` in the current directory and report its output.", "text typed for the prompt action; ask for a tool so the approve action has something to approve")
	fs.StringVar(&req.cfg.InterruptPrompt, "interrupt-prompt", "Count from 1 to 300, one number per line.", "text typed before the interrupt key; ask for a long turn so there is one to interrupt")
	fs.StringVar(&req.cfg.SubmitKey, "submit-key", "Enter", "tmux key name(s) that submit a typed line")
	fs.StringVar(&req.cfg.ApproveKey, "approve-key", "y", "tmux key name(s) that approve a tool call")
	fs.StringVar(&req.cfg.InterruptKey, "interrupt-key", "C-c", "tmux key name(s) that interrupt a turn")
	fs.StringVar(&req.cfg.ExitText, "exit", "/exit", "text typed, then submitted, to exit the agent")
	fs.StringVar(&req.cfg.ExitKey, "exit-key", "", `tmux key name(s) sent in one call to exit instead of --exit, e.g. "C-d C-d"`)
	fs.DurationVar(&req.cfg.StartWindow, "start-window", 10*time.Second, "how long the start action is watched")
	fs.DurationVar(&req.cfg.Window, "window", 8*time.Second, "how long each later action is watched")
	fs.DurationVar(&req.cfg.InterruptDelay, "interrupt-delay", 2*time.Second, "time between submitting the interrupt prompt and the interrupt key")
	fs.DurationVar(&req.cfg.StartTimeout, "start-timeout", 10*time.Second, "how long to wait for tmux to report the agent's pane")
	fs.DurationVar(&req.cfg.Poll, "poll", 100*time.Millisecond, "file snapshot interval")
	fs.BoolVar(&req.skipSmoke, "skip-smoke", false, "run phase A only: no driver primitives")
	fs.BoolVar(&req.smokeOnly, "smoke-only", false, "run phase B only: the driver primitives")
	fs.DurationVar(&req.smokeTimeout, "smoke-timeout", 180*time.Second, "the timeout passed to the driver for each primitive")
	fs.Var(&passEnv, "pass-env", "a variable of yours to hand to the agent and driver, by name (repeatable)")
	fs.BoolVar(&req.cfg.Keep, "keep", false, "keep the isolated /tmp/ofp-* directories")
	fs.StringVar(&req.out, "out", "", "report directory (default: the run-bundle root's _probe/<agent>-<ts>-<pid>)")
	fs.StringVar(&req.repoRoot, repoRootFlagName, ".", repoRootFlagUsage)
	if err := fs.Parse(args); err != nil {
		return req, flagParseError{cause: err}
	}
	if req.agent == "" && fs.NArg() > 0 {
		req.agent = fs.Arg(0)
		if err := fs.Parse(fs.Args()[1:]); err != nil {
			return req, flagParseError{cause: err}
		}
	}
	switch {
	case fs.NArg() > 0:
		return req, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case req.agent == "":
		return req, errors.New("an agent is required: of probe <agent>")
	case !agentSlug.MatchString(req.agent):
		return req, fmt.Errorf("agent %q is not a slug (lowercase letters, digits and dashes)", req.agent)
	case req.skipSmoke && req.smokeOnly:
		return req, errors.New("--skip-smoke and --smoke-only exclude each other")
	case req.cfg.Poll <= 0 || req.cfg.Window <= 0 || req.cfg.StartWindow <= 0 || req.cfg.StartTimeout <= 0 || req.smokeTimeout < time.Second:
		return req, errors.New("--poll, --window, --start-window and --start-timeout must be positive, --smoke-timeout at least 1s")
	}
	for _, k := range passEnv {
		if slices.Contains(probe.ReservedEnv, k) {
			return req, fmt.Errorf("--pass-env %s: the probe sets that variable itself", k)
		}
	}
	req.cfg.PassEnv = passEnv
	req.cfg.Agent = req.agent
	req.repoRoot = absRoot(req.repoRoot)
	if req.cfg.Tmux == "" {
		req.cfg.Tmux = pathutil.MustResolve("tmux")
	}
	return req, nil
}

// probeArgv decides what the probe launches. --argv wins. Otherwise an
// existing column's CLI binary is read from precheck.sh's CLI_BIN table, the
// only place the rig declares it (promote-recording.sh repeats it, and
// adapter-tables_test.sh keeps the two in step). The full launch line lives in
// each driver as bash, not as data, so the probe launches the bare binary.
func probeArgv(repoRoot, agent, argvFlag string) ([]string, string, error) {
	if argv := strings.Fields(argvFlag); len(argv) > 0 {
		return argv, "--argv", nil
	}
	precheck := filepath.Join(repoRoot, "tools", "onboarding-factory", "scripts", "precheck.sh")
	src, err := os.ReadFile(precheck) // #nosec G304 -- a fixed path under the caller's repo root
	if err != nil {
		return nil, "", fmt.Errorf("no --argv, and precheck.sh cannot be read for %s's CLI_BIN: %v", agent, err)
	}
	// An arm that parses at all proves the table's format is still the one
	// read here; without one, "no arm for this agent" would read the same as
	// "the table moved", and the next new column would blame itself.
	if !cliBinArm.Match(src) {
		return nil, "", fmt.Errorf("no --argv, and precheck.sh has no CLI_BIN arm this probe can read: its table format may have changed")
	}
	re := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(agent) + `\)\s*CLI_BIN="([^"]*)"`)
	m := re.FindSubmatch(src)
	switch {
	case m == nil:
		return nil, "", fmt.Errorf("%s has no CLI_BIN arm in precheck.sh; pass --argv \"<launch command>\"", agent)
	case strings.HasPrefix(string(m[1]), "@") || len(m[1]) == 0:
		return nil, "", fmt.Errorf("%s's CLI_BIN is %q, which names no binary to launch; pass --argv", agent, m[1])
	}
	return []string{string(m[1])}, "precheck.sh CLI_BIN", nil
}

var agentSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

var cliBinArm = regexp.MustCompile(`(?m)^\s*[a-z0-9][a-z0-9-]*\)\s*CLI_BIN="[^"]*"`)

func probeNow() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// probeOutDir creates the report directory: --out, or a fresh directory under
// the run-bundle root #2223's run-bundle.sh writes to. A probe is not a
// recording run, so it goes under _probe/ rather than <root>/<agent>/: the
// ledger in open PR #2251 reads every directory there as a run bundle and lists
// one without a run-manifest.json as unreadable.
func probeOutDir(flagOut, agent string) (string, error) {
	if flagOut != "" {
		if err := os.MkdirAll(flagOut, 0o700); err != nil {
			return "", err
		}
		if _, err := os.Stat(filepath.Join(flagOut, "probe.json")); err == nil {
			return "", fmt.Errorf("%s already holds a probe.json; pick another --out", flagOut)
		}
		return flagOut, nil
	}
	root := strings.TrimRight(os.Getenv("IRRLICHT_ONBOARD_RUNS_DIR"), "/")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("no --out, and no home directory for the run-bundle root: %v", err)
		}
		root = filepath.Join(home, ".local", "state", "irrlicht-onboard", "runs")
	}
	parent := filepath.Join(root, "_probe")
	if err := os.MkdirAll(parent, 0o700); err != nil { // #nosec G703 -- the run-bundle root the operator names (IRRLICHT_ONBOARD_RUNS_DIR) or their own home, as run-bundle.sh resolves it
		return "", err
	}
	dir := filepath.Join(parent, fmt.Sprintf("%s-%s-%d", agent, time.Now().UTC().Format("20060102T150405"), os.Getpid()))
	if err := os.Mkdir(dir, 0o700); err != nil { // #nosec G703 -- <root>/_probe/<validated agent slug>-<ts>-<pid> under that same root
		return "", err
	}
	return dir, nil
}

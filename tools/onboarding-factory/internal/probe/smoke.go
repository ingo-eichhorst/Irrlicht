package probe

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"irrlicht/core/pkg/daemonaddr"
)

// Primitives are the driver steps phase B smoke-tests, in report order: the
// lifecycle steps a scenario recipe needs beyond send and wait_turn (#2226).
var Primitives = []string{"slash", "resume", "restart", "sigkill", "exit_clean", "start_session"}

// Smoke results, as the report spells them.
const (
	ResultWorks          = "works"
	ResultNotImplemented = "not_implemented"
	ResultFailed         = "failed"
)

// SmokeCaveat is written into every smoke section: what "works" does and does
// not establish.
const SmokeCaveat = "works means the driver ran the recipe and exited 0 with driver.exit-reason ok. It does not prove the primitive's effect: the claudecode and codex sigkill arms end ok when they find no process to kill."

// SmokeConfig is one phase-B run.
type SmokeConfig struct {
	RepoRoot string
	Agent    string
	Tmux     string
	Timeout  time.Duration
	PassEnv  []string
	Keep     bool
	Log      io.Writer
}

// Smoke is the report's phase-B section.
type Smoke struct {
	Driver     string      `json:"driver,omitempty"`
	Elicits    []string    `json:"elicits,omitempty"`
	Skipped    string      `json:"skipped,omitempty"`
	Note       string      `json:"note,omitempty"`
	Primitives []Primitive `json:"primitives,omitempty"`
	// Base is the isolated directory phase B ran in; removed afterwards
	// unless --keep.
	Base string `json:"base,omitempty"`
}

// Primitive is one primitive's outcome.
type Primitive struct {
	Name   string `json:"name"`
	Result string `json:"result"`
	Reason string `json:"reason"`
	// Ran says whether the driver was run for it; a primitive the driver
	// does not declare is reported without a run.
	Ran        bool   `json:"ran"`
	ExitCode   int    `json:"exit_code,omitempty"`
	ExitReason string `json:"exit_reason,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	LogExcerpt string `json:"log_excerpt,omitempty"`
}

// SkippedSmoke is the smoke section of a probe run with --skip-smoke.
func SkippedSmoke(reason string) *Smoke { return &Smoke{Skipped: reason} }

// DriverPath is where an agent column's interactive driver lives.
func DriverPath(repoRoot, agent string) string {
	return filepath.Join(repoRoot, "replaydata", "agents", agent, "driver-interactive.sh")
}

// RunSmoke runs each primitive the agent's driver declares once, through the
// driver, in an isolated HOME. An agent with no driver yet is reported as
// skipped, not failed: the probe is for agents that have none. A driver that
// declares no DRIVE_ELICITS is an error, because nothing then says what it
// claims to drive.
func RunSmoke(ctx context.Context, cfg SmokeConfig) (*Smoke, error) {
	driver := DriverPath(cfg.RepoRoot, cfg.Agent)
	rel := relPath(cfg.RepoRoot, driver)
	src, err := os.ReadFile(driver) // #nosec G304 -- the driver path is built from the repo root and a validated agent slug
	if errors.Is(err, os.ErrNotExist) {
		return &Smoke{Skipped: "no driver at " + rel + " yet, so there are no primitives to smoke-test"}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", rel, err)
	}
	elicits, ok := ParseElicits(string(src))
	if !ok {
		return nil, fmt.Errorf("%s declares no DRIVE_ELICITS, so nothing says which primitives it drives; the smoke test cannot run, which is a failure, not a pass", rel)
	}
	base, err := newBase("home", "tmp", "t")
	if err != nil {
		return nil, err
	}
	defer func() {
		if !cfg.Keep {
			_ = os.RemoveAll(base)
		}
	}()
	sm := &Smoke{Driver: rel, Elicits: elicits, Note: SmokeCaveat, Base: base}
	home, tmp, tmuxDir := filepath.Join(base, "home"), filepath.Join(base, "tmp"), filepath.Join(base, "t")
	// TMUX_TMPDIR gives the driver's own tmux calls a server of their own, in
	// the base: tmux 3.8a put its default socket at $TMUX_TMPDIR/tmux-<uid>/default
	// when run that way on the Factory host.
	env := append(scrubbedEnv(home, tmp, cfg.PassEnv), "TMUX_TMPDIR="+tmuxDir,
		// run-cell.sh always exports IRRLICHT_BIND_ADDR (`export
		// IRRLICHT_BIND_ADDR="$ONBOARD_BIND"`), and drivers hand
		// ${IRRLICHT_BIND_ADDR:-} to the agent's pane for its hook beacon
		// (hermes, antigravity). Port 9 (discard) had no listener on the
		// Factory host (`nc -z 127.0.0.1 9` failed), so a beacon the agent
		// fires reaches no daemon.
		daemonaddr.EnvBindAddr+"=127.0.0.1:9")
	for _, name := range Primitives {
		if !slices.Contains(elicits, name) {
			sm.Primitives = append(sm.Primitives, Primitive{
				Name: name, Result: ResultNotImplemented,
				Reason: "not in the driver's DRIVE_ELICITS, so it was not run",
			})
			continue
		}
		if cfg.Log != nil {
			fmt.Fprintf(cfg.Log, "[probe] smoke: %s\n", name)
		}
		run := runDriver(ctx, driver, cfg.RepoRoot, filepath.Join(base, name), env, name, cfg.Timeout)
		killServers(cfg.Tmux, tmuxDir, env)
		result, reason := ClassifyPrimitive(name, run)
		sm.Primitives = append(sm.Primitives, Primitive{
			Name: name, Result: result, Reason: reason, Ran: true,
			ExitCode: run.ExitCode, ExitReason: run.Reason, DurationMS: ms(run.Duration),
			LogExcerpt: tail(run.Output, 20),
		})
		if ctx.Err() != nil {
			return sm, fmt.Errorf("interrupted during the %s smoke test: %w", name, ctx.Err())
		}
	}
	return sm, nil
}

// ParseElicits reads a driver's top-level DRIVE_ELICITS constant the way
// recipe-lint.sh's driver_elicits_from_file does: the first line starting
// `DRIVE_ELICITS=`, a trailing comment dropped, quotes of either kind
// stripped, split on whitespace. ok is false when there is no such line.
func ParseElicits(src string) ([]string, bool) {
	for _, line := range strings.Split(src, "\n") {
		raw, found := strings.CutPrefix(line, "DRIVE_ELICITS=")
		if !found {
			continue
		}
		if i := strings.Index(raw, "#"); i >= 0 {
			raw = raw[:i]
		}
		raw = strings.NewReplacer(`"`, "", "'", "").Replace(raw)
		f := strings.Fields(raw)
		slices.Sort(f)
		return slices.Compact(f), true
	}
	return nil, false
}

type recipeStep struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// RecipeFor is the scratch recipe that exercises one primitive. Each starts
// with a completed turn, because resume reuses that session's id and cwd and
// the lifecycle steps need a live session to act on. resume, restart and
// start_session end with a second turn, so "works" includes the new session
// answering. The shapes follow the committed claudecode recipes
// (1-2_session-end, 1-4_session-resume, 4-1's start_session).
func RecipeFor(primitive string) string {
	send := recipeStep{Type: "send", Text: "Reply with exactly the word: ok"}
	wait := recipeStep{Type: "wait_turn"}
	steps := []recipeStep{send, wait}
	switch primitive {
	case "slash":
		steps = append(steps, recipeStep{Type: "slash", Text: "/help"})
	case "resume", "restart", "start_session":
		steps = append(steps, recipeStep{Type: primitive}, send, wait)
	default:
		steps = append(steps, recipeStep{Type: primitive})
	}
	b, _ := json.Marshal(steps)
	return string(b)
}

// DriverRun is what one driver run left behind.
type DriverRun struct {
	ExitCode    int
	Reason      string
	ReasonFound bool
	TimedOut    bool
	Duration    time.Duration
	Output      string
	// StartErr is set when the driver could not be started at all.
	StartErr string
}

// runDriver runs the driver with the five arguments run-cell.sh passes it
// (staging, session uuid, timeout seconds, settings file, recipe JSON), in its
// own process group so an overrun can be ended as a whole: SIGTERM first, so
// the driver's cleanup trap tears its tmux session down, then SIGKILL.
func runDriver(ctx context.Context, driver, repoRoot, staging string, env []string, primitive string, timeout time.Duration) DriverRun {
	if err := os.MkdirAll(filepath.Join(staging, "cwd"), 0o700); err != nil {
		return DriverRun{ExitCode: -1, StartErr: err.Error()}
	}
	settings := filepath.Join(staging, "settings.json")
	if err := os.WriteFile(settings, []byte("{}\n"), 0o600); err != nil {
		return DriverRun{ExitCode: -1, StartErr: err.Error()}
	}
	outPath := filepath.Join(staging, "driver.out")
	out, err := os.Create(outPath) // #nosec G304 -- inside the probe's own temp base
	if err != nil {
		return DriverRun{ExitCode: -1, StartErr: err.Error()}
	}
	defer out.Close()

	rctx, cancel := context.WithTimeout(ctx, timeout+30*time.Second)
	defer cancel()
	secs := strconv.Itoa(int(timeout.Seconds()))
	cmd := exec.CommandContext(rctx, driver, staging, newUUID(), secs, settings, RecipeFor(primitive)) // #nosec G204 -- the agent's own driver under the repo root, with run-cell.sh's argument shape
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = repoRoot, env, out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 15 * time.Second
	start := time.Now()
	runErr := cmd.Run()
	run := DriverRun{Duration: time.Since(start), TimedOut: errors.Is(rctx.Err(), context.DeadlineExceeded)}
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // whatever of the group outlived the driver
	}
	switch {
	case cmd.ProcessState != nil:
		run.ExitCode = cmd.ProcessState.ExitCode()
	case runErr != nil:
		run.ExitCode, run.StartErr = -1, runErr.Error()
	}
	if b, err := os.ReadFile(filepath.Join(staging, "driver.exit-reason")); err == nil { // #nosec G304 -- inside the probe's own temp base
		run.Reason, run.ReasonFound = strings.TrimSpace(string(b)), true
	}
	run.Output = readTail(outPath, 64<<10)
	return run
}

var (
	stubLine    = regexp.MustCompile(`STUB: step type '([A-Za-z_]+)'`)
	unknownLine = regexp.MustCompile(`unknown step type:? '?([A-Za-z_]+)`)
)

// ClassifyPrimitive turns one driver run into works, not_implemented or
// failed. not_implemented is read only from the driver's own words — the
// not_implemented helper's "STUB: step type 'X'" line, or the default arm's
// "unknown step type: X" — never from exit code 3 alone, which
// mistral-vibe-v3 also uses to refuse a slash it does not allow. A stub that
// names a different step than the one under test means the recipe never
// reached the primitive, which is a failure of this smoke test, not a verdict
// on the primitive.
func ClassifyPrimitive(primitive string, run DriverRun) (string, string) {
	var other string
	for _, re := range []*regexp.Regexp{stubLine, unknownLine} {
		for _, m := range re.FindAllStringSubmatch(run.Output, -1) {
			switch {
			case m[1] == primitive && re == stubLine:
				return ResultNotImplemented, "the driver's " + primitive + " arm is a not_implemented stub"
			case m[1] == primitive:
				return ResultNotImplemented, "DRIVE_ELICITS declares " + primitive + ", but the driver has no case arm for it"
			case other == "":
				other = m[1]
			}
		}
	}
	switch {
	case other != "":
		return ResultFailed, "the recipe's " + other + " step is not driven by this driver, so " + primitive + " was never reached"
	case run.StartErr != "":
		return ResultFailed, "the driver did not start: " + run.StartErr
	case run.TimedOut:
		return ResultFailed, "the driver overran its timeout and was stopped"
	case run.ExitCode == 0 && run.ReasonFound && run.Reason == "ok":
		return ResultWorks, "exit 0, driver.exit-reason ok"
	case !run.ReasonFound:
		return ResultFailed, fmt.Sprintf("exit %d, and the driver wrote no driver.exit-reason", run.ExitCode)
	default:
		return ResultFailed, fmt.Sprintf("exit %d, driver.exit-reason %s", run.ExitCode, run.Reason)
	}
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// readTail returns at most the last maxBytes bytes of a file.
func readTail(path string, maxBytes int64) string {
	f, err := os.Open(path) // #nosec G304 -- inside the probe's own temp base
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > maxBytes {
		_, _ = f.Seek(-maxBytes, io.SeekEnd)
	}
	b, _ := io.ReadAll(f)
	return string(b)
}

// killServers ends every tmux server whose socket is under dir: the private
// servers a driver started with TMUX_TMPDIR=dir, whatever socket names it
// used.
func killServers(bin, dir string, env []string) {
	sockets, _ := filepath.Glob(filepath.Join(dir, "tmux-*", "*"))
	for _, sock := range sockets {
		session{bin: bin, socket: sock, env: env}.kill()
	}
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

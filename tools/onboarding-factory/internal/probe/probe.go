package probe

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"irrlicht/core/pkg/pathutil"
)

// Schema names the probe.json layout.
const Schema = "of-probe/v1"

// psEvery is how many file polls pass between two process-table samples. A
// sample is two ps calls over the whole table — 38ms on the Factory host,
// timed with `time (ps -A -o pid=,ppid=,pgid=,comm=; ps -A -ww -o pid=,args=)`
// — against the 100ms poll a fresh HOME's walk fits into many times over, so
// it runs at a fifth of the poll rate. Every action also takes one on its
// first poll and one at its end.
const psEvery = 5

// Config is one phase-A probe: the agent, how to drive it, and how long to
// watch each action.
type Config struct {
	Agent      string
	Argv       []string
	ArgvSource string
	Tmux       string

	Prompt          string
	InterruptPrompt string
	SubmitKey       string
	ApproveKey      string
	InterruptKey    string
	ExitText        string
	ExitKey         string

	// StartWindow is how long the start action is watched: a CLI takes
	// longer to boot than to react to a key. Window is every other action's.
	StartWindow    time.Duration
	Window         time.Duration
	InterruptDelay time.Duration
	StartTimeout   time.Duration
	Poll           time.Duration

	PassEnv []string
	Keep    bool
	Log     io.Writer
}

// Report is probe.json.
type Report struct {
	Schema         string   `json:"schema"`
	Agent          string   `json:"agent"`
	Argv           []string `json:"argv,omitempty"`
	ArgvSource     string   `json:"argv_source,omitempty"`
	StartedAt      string   `json:"started_at"`
	EndedAt        string   `json:"ended_at"`
	PollIntervalMS int64    `json:"poll_interval_ms,omitempty"`
	Keys           *Keys    `json:"keys,omitempty"`
	Roots          []string `json:"roots,omitempty"`
	BlindSpots     []string `json:"blind_spots,omitempty"`
	// Error is set when the probe could not observe what it set out to; the
	// command then exits non-zero.
	Error    string `json:"error,omitempty"`
	AgentPID int    `json:"agent_pid,omitempty"`
	// AgentExitedMS is when the agent's pane process was first seen gone, in
	// ms from the start of the action named by AgentExitedDuring. Null when
	// it was alive when the probe ended it.
	AgentExitedMS     *int64    `json:"agent_exited_ms"`
	AgentExitedDuring string    `json:"agent_exited_during,omitempty"`
	Actions           []Action  `json:"actions"`
	Leftover          []Process `json:"leftover_processes,omitempty"`
	Smoke             *Smoke    `json:"smoke,omitempty"`
	// Base is the isolated directory the probe ran in; removed afterwards
	// unless --keep.
	Base string `json:"base,omitempty"`
}

// Keys records what the probe typed, so a reader can tell a screen the agent
// never got past from one it was never sent.
type Keys struct {
	Prompt          string `json:"prompt"`
	Submit          string `json:"submit"`
	Approve         string `json:"approve"`
	InterruptPrompt string `json:"interrupt_prompt"`
	Interrupt       string `json:"interrupt"`
	Exit            string `json:"exit"`
}

// Action is one step of the probe script and what was seen during its window.
type Action struct {
	Name      string `json:"name"`
	StartedAt string `json:"started_at"`
	// Sent is what the probe did at the action's start.
	Sent string `json:"sent"`
	// WindowMS is how long the action was watched: --window, or longer when
	// sending its keys took longer than that.
	WindowMS     int64     `json:"window_ms"`
	Polls        int       `json:"polls"`
	MaxPollGapMS int64     `json:"max_poll_gap_ms"`
	Writes       []Write   `json:"writes"`
	Processes    []Process `json:"processes"`
	// AgentAliveAtEnd says whether the pane's process existed when the window
	// closed.
	AgentAliveAtEnd bool     `json:"agent_alive_at_end"`
	PaneTail        string   `json:"pane_tail"`
	Unreadable      []string `json:"unreadable,omitempty"`
	Errors          []string `json:"errors,omitempty"`
}

// BlindSpots is what the unprivileged watcher cannot see, written into every
// report so its reader cannot take a silence for a measurement.
var BlindSpots = []string{
	"Writes outside the isolated HOME, the working directory and TMPDIR are invisible: no root-only tracer (fs_usage, eslogger) runs on the probe host, so nothing system-wide is watched.",
	"A file created and removed between two polls is invisible, and several writes to one file between two polls count as one event.",
	"Latency is bracketed by the polls, not measured: earliest_ms and latency_ms are the last poll that missed a change and the end of the poll that saw it; max_poll_gap_ms is the achieved poll spacing.",
	"Processes are sampled every few polls and at each action's end, so a process that starts and exits between two samples is missed.",
	"A directory is reported only when it appears or disappears; its own mtime changes with every entry in it and is not listed.",
}

type prober struct {
	cfg     Config
	ps      string
	roots   []Root
	sess    session
	prev    snapshot
	polls   int
	track   *tracker
	agent   int
	exited  *int64
	during  string
	relArgs func(string) string
}

// Run executes the phase-A script — start, prompt, approve, interrupt, exit —
// and returns its report. A non-nil error means the report carries an Error
// and the probe did not observe what it set out to.
func Run(ctx context.Context, cfg Config) (*Report, error) {
	rep := &Report{
		Schema: Schema, Agent: cfg.Agent, Argv: cfg.Argv, ArgvSource: cfg.ArgvSource,
		StartedAt: now(), PollIntervalMS: ms(cfg.Poll), BlindSpots: BlindSpots, Actions: []Action{},
		Keys: &Keys{
			Prompt: cfg.Prompt, Submit: cfg.SubmitKey, Approve: cfg.ApproveKey,
			InterruptPrompt: cfg.InterruptPrompt, Interrupt: cfg.InterruptKey, Exit: exitLabel(cfg),
		},
	}
	fail := func(err error) (*Report, error) {
		rep.Error = err.Error()
		rep.EndedAt = now()
		return rep, err
	}
	base, err := os.MkdirTemp("/tmp", "ofp-") // a short path: Unix socket paths are capped at 104 bytes on macOS
	if err != nil {
		return fail(fmt.Errorf("create the isolated base: %w", err))
	}
	rep.Base = base
	defer func() {
		if !cfg.Keep {
			_ = os.RemoveAll(base)
		}
	}()
	home, cwd, tmp := filepath.Join(base, "home"), filepath.Join(base, "work"), filepath.Join(base, "tmp")
	for _, d := range []string{home, cwd, tmp} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return fail(fmt.Errorf("create %s: %w", d, err))
		}
	}
	env := scrubbedEnv(home, tmp, cfg.PassEnv)
	p := &prober{
		cfg:     cfg,
		ps:      pathutil.MustResolve("ps"),
		roots:   []Root{{"home", home}, {"cwd", cwd}, {"tmp", tmp}},
		sess:    session{bin: cfg.Tmux, socket: filepath.Join(base, "tmux.sock"), env: env},
		relArgs: relativizer(base, home, cwd, tmp),
	}
	rep.Roots = []string{"home = the isolated HOME", "cwd = the agent's working directory", "tmp = the agent's TMPDIR"}
	if p.prev, err = takeSnapshot(p.roots); err != nil {
		return fail(err)
	}
	defer p.sess.kill()

	// start
	t0 := time.Now()
	p.logf("start: %s", strings.Join(cfg.Argv, " "))
	if err := p.sess.start(cwd, pathutil.MustResolve("env"), env, cfg.Argv); err != nil {
		return fail(fmt.Errorf("the agent's pane did not start: %w", err))
	}
	pid, why := p.sess.panePID(cfg.StartTimeout)
	if pid == 0 {
		return fail(fmt.Errorf("tmux reported no pane pid within %s, so the agent's pane never started or exited at once (%s); nothing was observed", cfg.StartTimeout, why))
	}
	p.agent, rep.AgentPID = pid, pid
	p.track = newTracker(pid)
	steps := []struct {
		name string
		sent string
		send func() []string
	}{
		{"start", "launched " + strings.Join(cfg.Argv, " "), func() []string { return nil }},
		{"prompt", fmt.Sprintf("typed %q, then %s", cfg.Prompt, keyLabel(cfg.SubmitKey)), func() []string {
			return p.typeAndSubmit(cfg.Prompt)
		}},
		{"approve", "pressed " + keyLabel(cfg.ApproveKey), func() []string { return errs(p.sess.sendKeys(cfg.ApproveKey)) }},
		{"interrupt", fmt.Sprintf("typed %q, then %s; %s later pressed %s", cfg.InterruptPrompt, keyLabel(cfg.SubmitKey), cfg.InterruptDelay, keyLabel(cfg.InterruptKey)), func() []string {
			e := p.typeAndSubmit(cfg.InterruptPrompt)
			if !sleepCtx(ctx, cfg.InterruptDelay) {
				return e
			}
			return append(e, errs(p.sess.sendKeys(cfg.InterruptKey))...)
		}},
		{"exit", exitLabel(cfg), func() []string {
			if cfg.ExitKey != "" {
				return errs(p.sess.sendKeys(cfg.ExitKey))
			}
			return p.typeAndSubmit(cfg.ExitText)
		}},
	}
	for i, st := range steps {
		if i > 0 {
			t0 = time.Now()
			p.logf("%s: %s", st.name, st.sent)
		}
		a := Action{Name: st.name, StartedAt: t0.UTC().Format(time.RFC3339Nano), Sent: st.sent}
		window := cfg.Window
		if i == 0 {
			window = cfg.StartWindow
		}
		if err := p.observe(ctx, &a, t0, t0.Add(window), st.send); err != nil {
			rep.Actions = append(rep.Actions, a)
			return fail(err)
		}
		rep.Actions = append(rep.Actions, a)
	}
	rep.AgentExitedMS, rep.AgentExitedDuring = p.exited, p.during

	// Teardown: end the session, then list what outlived it before removing
	// that too. An agent that leaves a daemon behind shows up here.
	p.sess.kill()
	rep.Leftover = p.leftovers()
	rep.EndedAt = now()
	return rep, nil
}

func (p *prober) typeAndSubmit(text string) []string {
	var out []string
	if text != "" {
		out = append(out, errs(p.sess.sendLiteral(text))...)
		// The drivers pause 0.3s between the text and the submit key; codex's
		// Ink-based input has dropped an Enter sent right behind the text
		// (claudecode's step_send says so).
		time.Sleep(300 * time.Millisecond)
	}
	return append(out, errs(p.sess.sendKeys(p.cfg.SubmitKey))...)
}

// observe runs the action's send on its own goroutine and polls the roots
// every cfg.Poll from the action's start until `until` (or until the send
// returns, if that is later), folding each poll's changes into the action. The
// send runs alongside the polls because it takes time of its own — the pause
// between text and submit key, the interrupt delay — and a write landing
// during it would otherwise be bracketed by one poll gap that long. It samples
// the process tree on the first poll, every psEvery polls and once more at the
// end, and checks on every poll whether the agent is still alive.
func (p *prober) observe(ctx context.Context, a *Action, t0, until time.Time, send func() []string) error {
	writes := newWriteLog(t0)
	procs := newProcessLog(t0, p.relArgs)
	unreadable := map[string]bool{}
	sent := make(chan []string, 1)
	go func() { sent <- send() }()
	sendDone := false
	defer func() {
		if !sendDone {
			a.Errors = <-sent
		}
	}()
	for {
		gap, err := p.poll(writes, unreadable)
		if err != nil {
			return err
		}
		a.Polls++
		if g := ms(gap); g > a.MaxPollGapMS {
			a.MaxPollGapMS = g
		}
		if !pidAlive(p.agent) && p.exited == nil {
			d := ms(time.Since(t0))
			p.exited, p.during = &d, a.Name
		}
		if !sendDone {
			select {
			case a.Errors = <-sent:
				sendDone = true
			default:
			}
		}
		last := (sendDone && !time.Now().Before(until)) || ctx.Err() != nil
		if last {
			rows, err := p.sample()
			if err != nil {
				return err
			}
			a.Processes = procs.final(rows, time.Now())
			break
		}
		if a.Polls == 1 || p.polls%psEvery == 0 {
			rows, err := p.sample()
			if err != nil {
				return err
			}
			procs.add(rows, time.Now())
		}
		wait := time.Until(p.prev.start.Add(p.cfg.Poll))
		if rem := time.Until(until); rem < wait {
			wait = rem
		}
		sleepCtx(ctx, wait)
	}
	a.WindowMS = ms(time.Since(t0))
	a.Writes = writes.writes()
	if a.Writes == nil {
		a.Writes = []Write{}
	}
	a.AgentAliveAtEnd = pidAlive(p.agent)
	a.PaneTail = p.sess.paneTail(40)
	for u := range unreadable {
		a.Unreadable = append(a.Unreadable, u)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("interrupted during %s: %w", a.Name, ctx.Err())
	}
	return nil
}

func (p *prober) poll(writes *writeLog, unreadable map[string]bool) (time.Duration, error) {
	cur, err := takeSnapshot(p.roots)
	if err != nil {
		return 0, err
	}
	writes.add(diffSnapshots(p.prev, cur), p.prev, cur)
	for _, u := range cur.unreadable {
		unreadable[u] = true
	}
	gap := cur.start.Sub(p.prev.start)
	p.prev = cur
	p.polls++
	return gap, nil
}

func (p *prober) sample() ([]psRow, error) {
	table, err := readProcessTable(p.ps)
	if err != nil {
		return nil, fmt.Errorf("the process tree cannot be read: %w", err)
	}
	return p.track.update(table), nil
}

// maxLeftoverKills bounds how many processes teardown will kill. A probed
// CLI leaves a handful at most; a tracked set larger than this means the
// tracker adopted processes that are not the agent's, and killing them is the
// one mistake teardown must not make.
const maxLeftoverKills = 64

// leftovers lists the agent's processes still alive after its tmux server was
// killed, then ends them. It gives them up to a second to exit on their own
// first. A pid is killed only if it is still the process the probe
// tracked (stillOurs), is not pid 1 or below, the probe itself or its parent,
// and the set is no larger than maxLeftoverKills.
func (p *prober) leftovers() []Process {
	if p.track == nil {
		return nil
	}
	var rows []psRow
	for deadline := time.Now().Add(time.Second); ; {
		table, err := readProcessTable(p.ps)
		if err != nil {
			return nil
		}
		rows = p.track.update(table)
		if len(rows) == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	out := make([]Process, 0, len(rows))
	for _, r := range rows {
		out = append(out, Process{PID: r.PID, PPID: r.PPID, PGID: r.PGID, Comm: p.relArgs(r.Comm), Args: p.relArgs(r.Args), AliveAtEnd: true})
	}
	if len(rows) > maxLeftoverKills {
		p.logf("teardown: %d processes outlived the session, more than the %d a probed agent plausibly leaves; killing none of them", len(rows), maxLeftoverKills)
		return out
	}
	for _, r := range rows {
		if killable(r.PID) && p.track.stillOurs(r) {
			_ = syscall.Kill(r.PID, syscall.SIGKILL)
		}
	}
	return out
}

// killable rules out the pids teardown must never signal whatever the
// tracker says: init and below, the probe itself, and the probe's parent.
func killable(pid int) bool {
	return pid > 1 && pid != os.Getpid() && pid != os.Getppid()
}

func (p *prober) logf(format string, args ...any) {
	if p.cfg.Log != nil {
		fmt.Fprintf(p.cfg.Log, "[probe] "+format+"\n", args...)
	}
}

func exitLabel(cfg Config) string {
	if cfg.ExitKey != "" {
		return "pressed " + cfg.ExitKey
	}
	return fmt.Sprintf("typed %q, then %s", cfg.ExitText, keyLabel(cfg.SubmitKey))
}

// keyLabel names a key flag's value in the report; an empty one sends nothing.
func keyLabel(keys string) string {
	if strings.TrimSpace(keys) == "" {
		return "no key"
	}
	return keys
}

// relativizer rewrites the probe's own paths in a command line so the report
// reads $HOME/… rather than /tmp/ofp-xxxx/home/…. macOS resolves /tmp to
// /private/tmp, so both spellings are rewritten.
func relativizer(base, home, cwd, tmp string) func(string) string {
	var pairs []string
	for _, prefix := range []string{"/private", ""} {
		pairs = append(pairs, prefix+home, "$HOME", prefix+cwd, "$CWD", prefix+tmp, "$TMPDIR", prefix+base, "$PROBE")
	}
	r := strings.NewReplacer(pairs...)
	return r.Replace
}

func errs(err error) []string {
	if err == nil {
		return nil
	}
	return []string{err.Error()}
}

// sleepCtx sleeps d or until ctx is done, and reports whether it slept the
// whole way.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

package probe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"irrlicht/core/pkg/pathutil"
)

// Schema names the probe.json layout.
const Schema = "of-probe/v1"

// psEvery is how many file polls pass between two process-table samples. A
// sample is two ps calls over the whole table — 38ms on the Factory host,
// timed with `time (LC_ALL=C ps -A -o pid=,ppid=,pgid=,lstart=,comm=; ps -A
// -ww -o pid=,args=)` — against the 100ms poll a fresh HOME's walk fits into many times over, so
// it runs at a fifth of the poll rate. Every action also takes one on its
// first poll and one at its end.
const psEvery = 5

// settleAfterSend is how long, at least, an action is still watched after its
// last key, so that what the last key causes lands in its own action rather
// than the next one. It lengthens the window only when the keys took nearly
// all of it, or longer.
const settleAfterSend = time.Second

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
	// StoppedDuring names the action phase A stopped in, on Error, before
	// its script ended.
	StoppedDuring string `json:"stopped_during,omitempty"`
	// AgentExitedMS is when the agent's pane process was first seen gone, in
	// ms from the start of the action named by AgentExitedDuring. Null when
	// it was alive when the probe ended it, or when phase A stopped early
	// (StoppedDuring) before it exited. AgentExitStatus is its exit status
	// and AgentExitSignal the signal that ended it, as tmux reported them: a
	// process a signal ended has no exit status.
	AgentExitedMS     *int64     `json:"agent_exited_ms"`
	AgentExitedDuring string     `json:"agent_exited_during,omitempty"`
	AgentExitStatus   *int       `json:"agent_exit_status,omitempty"`
	AgentExitSignal   string     `json:"agent_exit_signal,omitempty"`
	Actions           []Action   `json:"actions"`
	Leftover          []Leftover `json:"leftover_processes,omitempty"`
	Smoke             *Smoke     `json:"smoke,omitempty"`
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
	// Sent is what the probe did at the action's start, or would have done:
	// Skipped says why it did not, because the agent had already exited.
	Sent    string `json:"sent"`
	Skipped string `json:"skipped,omitempty"`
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
	// Errors are what sending the action's keys returned and, when the action
	// ended early, the failure that ended it.
	Errors []string `json:"errors,omitempty"`
}

// BlindSpots is what the unprivileged watcher cannot see, written into every
// report so its reader cannot take a silence for a measurement.
var BlindSpots = []string{
	"Writes outside the isolated HOME, the working directory and TMPDIR are invisible: no root-only tracer (fs_usage, eslogger) runs on the probe host, so nothing system-wide is watched.",
	"A file created and removed between two polls is invisible, and several writes to one file between two polls count as one event.",
	"Latency is bracketed by the polls, not measured: earliest_ms and latency_ms are the last poll that missed a change and the end of the poll that saw it; max_poll_gap_ms is the achieved poll spacing.",
	"Processes are sampled every few polls and at each action's end, so a process that starts and exits between two samples is missed.",
	"A directory is reported only when it appears or disappears; its own mtime changes with every entry in it and is not listed.",
	"Once the agent's process has exited, the remaining actions are neither sent nor watched, so what a leftover process writes after that is missed.",
	"A process the agent leaves running is listed and killed when a process sample saw it as the agent's descendant, or when a process sample lists it in the process group the agent's pane process leads and either it started no later than the second in which a sample first found the agent gone, or a process the probe tracked is still in that group at that same sample. Two kinds are neither listed nor killed: one the agent starts in a process group or session of its own and orphans between two process samples (every fifth poll: 500 ms at the default --poll), and one in the agent's group that started in a later second than the sample that found the agent gone and that no process sample lists before the last process the probe tracked in that group has exited (an uploader an exit hook starts as it exits, two seconds after the agent was gone).",
}

type prober struct {
	cfg    Config
	roots  []Root
	sess   session
	prev   snapshot
	polls  int
	track  *tracker
	exited *int64
	during string
	// lastStart and lastName are the last action that ran.
	lastStart time.Time
	lastName  string
	relArgs   func(string) string
	sys       system
}

// Run executes the phase-A script — start, prompt, approve, interrupt, exit —
// and returns its report. A non-nil error means the report carries an Error
// and the probe did not observe what it set out to.
func Run(ctx context.Context, cfg Config) (rep *Report, err error) {
	rep = &Report{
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
	base, err := newBase("home", "work", "tmp")
	if err != nil {
		return fail(err)
	}
	rep.Base = base
	defer func() {
		if !cfg.Keep {
			_ = os.RemoveAll(base)
		}
	}()
	home, cwd, tmp := filepath.Join(base, "home"), filepath.Join(base, "work"), filepath.Join(base, "tmp")
	conf := filepath.Join(base, "tmux.conf")
	if err := os.WriteFile(conf, []byte(tmuxConf), 0o600); err != nil {
		return fail(fmt.Errorf("write %s: %w", conf, err))
	}
	p := &prober{
		cfg:     cfg,
		roots:   []Root{{"home", home}, {"cwd", cwd}, {"tmp", tmp}},
		sess:    session{bin: cfg.Tmux, socket: filepath.Join(base, "tmux.sock"), env: scrubbedEnv(home, tmp, cfg.PassEnv)},
		relArgs: relativizer(base, home, cwd, tmp),
		sys:     liveSystem(pathutil.MustResolve("ps")),
	}
	// Teardown runs on every path from here on, a failed or interrupted probe
	// included: an agent that left a daemon behind leaves it whether or not
	// the probe got to its last action. It runs before the base is removed.
	defer func() {
		err = p.concludeWithTeardown(rep, err)
		rep.EndedAt = now()
	}()
	rep.Roots = []string{"home = the isolated HOME", "cwd = the agent's working directory", "tmp = the agent's TMPDIR"}
	if p.prev, err = takeSnapshot(p.roots); err != nil {
		return fail(err)
	}

	// start
	t0 := time.Now()
	p.logf("start: %s", strings.Join(cfg.Argv, " "))
	printed, err := p.sess.start(cwd, conf, cfg.Argv)
	if err != nil {
		return fail(fmt.Errorf("the agent's pane did not start: %w", err))
	}
	pid, dead, why := p.sess.panePID(cfg.StartTimeout)
	if pid == 0 && !dead {
		return fail(fmt.Errorf("tmux reported no pane pid within %s, so the agent's pane never started (%s); nothing was observed", cfg.StartTimeout, why))
	}
	// A pane already dead has no #{pane_pid}: the agent exited before it
	// could be read there. new-session printed it as it made the pane, so the
	// tracker still has a root, and what the agent left in its group is
	// still found. Without that pid the root is 0, which tracks nothing, and
	// teardown says what is then unknown.
	if dead {
		pid = printed
	}
	rep.AgentPID = pid
	p.track = newTracker(pid)
	if err := p.runScript(ctx, rep, t0); err != nil {
		return fail(err)
	}
	return rep, nil
}

// scriptStep is one action of the phase-A script: what the report says was
// sent, and the send itself, which returns the errors it met.
type scriptStep struct {
	name string
	sent string
	send func() []string
}

// script is phase A in order. The first step sends nothing: the launch it
// names has already happened.
func (p *prober) script(ctx context.Context) []scriptStep {
	cfg := p.cfg
	return []scriptStep{
		{"start", "launched " + strings.Join(cfg.Argv, " "), func() []string { return nil }},
		{"prompt", fmt.Sprintf("typed %q, then %s", cfg.Prompt, keyLabel(cfg.SubmitKey)), func() []string {
			return p.typeAndSubmit(ctx, cfg.Prompt)
		}},
		{"approve", "pressed " + keyLabel(cfg.ApproveKey), func() []string { return p.press(ctx, cfg.ApproveKey) }},
		{"interrupt", fmt.Sprintf("typed %q, then %s; %s later pressed %s", cfg.InterruptPrompt, keyLabel(cfg.SubmitKey), cfg.InterruptDelay, keyLabel(cfg.InterruptKey)), func() []string {
			e := p.typeAndSubmit(ctx, cfg.InterruptPrompt)
			if !sleepCtx(ctx, cfg.InterruptDelay) {
				return e
			}
			return append(e, p.press(ctx, cfg.InterruptKey)...)
		}},
		{"exit", exitLabel(cfg), func() []string {
			if cfg.ExitKey != "" {
				return p.press(ctx, cfg.ExitKey)
			}
			return p.typeAndSubmit(ctx, cfg.ExitText)
		}},
	}
}

// runScript observes the script's actions one after the other and adds each to
// the report; one that comes after the agent has exited is added as skipped.
// t0 is when the start action began, which is before its pane existed. It stops
// at the first action that could not be observed and returns why.
func (p *prober) runScript(ctx context.Context, rep *Report, t0 time.Time) error {
	for i, st := range p.script(ctx) {
		if p.exited != nil {
			rep.Actions = append(rep.Actions, Action{
				Name: st.name, Sent: st.sent, Writes: []Write{},
				Skipped: fmt.Sprintf("the agent had exited, %d ms into the %s action", *p.exited, p.during),
			})
			continue
		}
		if i > 0 {
			t0 = time.Now()
			p.logf("%s: %s", st.name, st.sent)
		}
		a := Action{Name: st.name, StartedAt: t0.UTC().Format(time.RFC3339Nano), Sent: st.sent}
		window := p.cfg.Window
		if i == 0 {
			window = p.cfg.StartWindow
		}
		p.lastStart, p.lastName = t0, st.name
		if err := p.observe(ctx, &a, t0, t0.Add(window), st.send); err != nil {
			rep.Actions = append(rep.Actions, a)
			rep.StoppedDuring = st.name
			return err
		}
		rep.Actions = append(rep.Actions, a)
	}
	return nil
}

// concludeWithTeardown tears down and returns the error the probe ends with.
// That is err, the probe's own, when it had one; a teardown failure is then
// added to the report's Error, and otherwise becomes it.
func (p *prober) concludeWithTeardown(rep *Report, err error) error {
	terr := p.teardown(rep)
	if terr == nil {
		return err
	}
	if err == nil {
		rep.Error = terr.Error()
		return terr
	}
	rep.Error += "; " + terr.Error()
	return err
}

// teardown ends the session and records how the agent ended, then lists what
// outlived the session and kills it. It returns an error when it could not
// tell what was left, or refused to kill it.
func (p *prober) teardown(rep *Report) error {
	// tmux keeps the dead pane (remain-on-exit), so it is the authority on
	// whether the agent exited: one that exited after the last poll is still
	// recorded, as first seen gone now.
	if end := p.sess.deadStatus(); end.dead {
		rep.AgentExitStatus, rep.AgentExitSignal = end.status, end.signal
		if p.exited == nil && p.lastName != "" {
			d := ms(time.Since(p.lastStart))
			p.exited, p.during = &d, p.lastName
		}
	}
	rep.AgentExitedMS, rep.AgentExitedDuring = p.exited, p.during
	p.sess.kill()
	if p.track == nil {
		return nil
	}
	if p.track.root <= 1 {
		return errors.New("the agent's process exited before tmux reported its pid, and new-session printed none: what it left running cannot be found")
	}
	left, err := reap(p.track, p.sys, p.relArgs)
	rep.Leftover = left
	for _, l := range left {
		if !l.Killed {
			p.logf("teardown: left pid %d `%s` running: %s", l.PID, l.command(), l.NotKilled)
		}
	}
	return err
}

// submitPause is the pause between a typed line and its submit key. The
// drivers pause 0.3s there; codex's Ink-based input has dropped an Enter sent
// right behind the text (claudecode's step_send says so). A variable so that a
// test can widen the window it interrupts.
var submitPause = 300 * time.Millisecond

// typeAndSubmit types text, pauses, and presses the submit key. Nothing is
// sent once ctx is done: an interrupt in the pause stops the submit, so no key
// reaches an agent the operator has just stopped the probe for.
func (p *prober) typeAndSubmit(ctx context.Context, text string) []string {
	var out []string
	if text != "" {
		if ctx.Err() != nil {
			return nil
		}
		out = append(out, errs(p.sess.sendLiteral(text))...)
		if !sleepCtx(ctx, submitPause) {
			return out
		}
	}
	return append(out, p.press(ctx, p.cfg.SubmitKey)...)
}

// press sends keys unless ctx is done.
func (p *prober) press(ctx context.Context, keys string) []string {
	if ctx.Err() != nil {
		return nil
	}
	return errs(p.sess.sendKeys(keys))
}

// observe runs the action's send on its own goroutine and polls the roots
// every cfg.Poll from the action's start until `until` (or until the send
// returns, if that is later), folding each poll's changes into the action. The
// send runs alongside the polls because it takes time of its own — the pause
// between text and submit key, the interrupt delay — and a write landing
// during it would otherwise be bracketed by one poll gap that long. It samples
// the process tree on the first poll, every psEvery polls and once more at the
// end, and checks on every poll whether the agent is still alive. Every return
// fills in the action, a failed one included, and a failure is recorded on it:
// writes seen before a snapshot or ps failure are kept, and the action never
// reads as a measured silence.
func (p *prober) observe(ctx context.Context, a *Action, t0, until time.Time, send func() []string) (err error) {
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
		a.WindowMS = ms(time.Since(t0))
		a.Writes = writes.writes()
		p.closeAction(a, unreadable, err)
	}()
	for {
		if err := p.pollAction(a, t0, writes, unreadable); err != nil {
			return err
		}
		if !sendDone {
			sendDone, until = takeSent(a, sent, until)
		}
		if lastPoll(ctx, sendDone, until) {
			break
		}
		if err := p.sampleIfDue(a, procs); err != nil {
			return err
		}
		sleepCtx(ctx, p.nextPollIn(until))
	}
	if !sendDone {
		// An interrupted action's send stops at its next pause, but a
		// key it is already sending still lands: the last sample waits
		// for it, so it sees what that key started.
		a.Errors, sendDone = <-sent, true
	}
	rows, err := p.sample()
	if err != nil {
		return err
	}
	a.Processes = procs.final(rows, time.Now())
	if ctx.Err() != nil {
		return fmt.Errorf("interrupted during %s: %w", a.Name, ctx.Err())
	}
	return nil
}

// closeAction records how the agent and its pane look as the action ends, what
// could not be read during it, and the failure that ended it, if one did.
func (p *prober) closeAction(a *Action, unreadable map[string]bool, err error) {
	a.AgentAliveAtEnd = pidAlive(p.track.root)
	a.PaneTail = p.sess.paneTail(40)
	for u := range unreadable {
		a.Unreadable = append(a.Unreadable, u)
	}
	if err != nil {
		a.Errors = append(a.Errors, err.Error())
	}
}

// pollAction polls the roots once for the action, and records the agent's exit
// on the first poll that finds it gone.
func (p *prober) pollAction(a *Action, t0 time.Time, writes *writeLog, unreadable map[string]bool) error {
	gap, err := p.poll(writes, unreadable)
	if err != nil {
		return err
	}
	a.Polls++
	if g := ms(gap); g > a.MaxPollGapMS {
		a.MaxPollGapMS = g
	}
	if !pidAlive(p.track.root) && p.exited == nil {
		d := ms(time.Since(t0))
		p.exited, p.during = &d, a.Name
	}
	return nil
}

// takeSent records what the action's send returned, once it has. It reports
// whether it has, and the end of the action's window: `until`, or
// settleAfterSend from now when that is later.
func takeSent(a *Action, sent <-chan []string, until time.Time) (bool, time.Time) {
	select {
	case a.Errors = <-sent:
		if settle := time.Now().Add(settleAfterSend); settle.After(until) {
			until = settle
		}
		return true, until
	default:
		return false, until
	}
}

// lastPoll reports whether the poll just taken ends the action: its send has
// returned and its window is over, or ctx is done.
func lastPoll(ctx context.Context, sendDone bool, until time.Time) bool {
	return (sendDone && !time.Now().Before(until)) || ctx.Err() != nil
}

// sampleIfDue samples the process tree on the action's first poll and on every
// psEvery-th poll of the probe.
func (p *prober) sampleIfDue(a *Action, procs *processLog) error {
	if a.Polls != 1 && p.polls%psEvery != 0 {
		return nil
	}
	rows, err := p.sample()
	if err != nil {
		return err
	}
	procs.add(rows, time.Now())
	return nil
}

// nextPollIn is how long to wait before the next poll: until one is due, or
// until the window ends if that is sooner. The wait never shortens below the
// poll cadence once the window has passed: the loop is then waiting on the
// send, not on the window.
func (p *prober) nextPollIn(until time.Time) time.Duration {
	wait := time.Until(p.prev.start.Add(p.cfg.Poll))
	if rem := time.Until(until); rem > 0 && rem < wait {
		wait = rem
	}
	return wait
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
	table, err := p.sys.table()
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

// Leftover is a process of the agent's that outlived its tmux session, and
// what teardown did about it.
type Leftover struct {
	PID       int    `json:"pid"`
	PPID      int    `json:"ppid"`
	PGID      int    `json:"pgid"`
	Comm      string `json:"comm"`
	Args      string `json:"args"`
	Killed    bool   `json:"killed"`
	NotKilled string `json:"not_killed,omitempty"`
}

func (l Leftover) command() string { return command(Process{Comm: l.Comm, Args: l.Args}) }

// system is what teardown does to the machine. It is a value so that the
// teardown tests can hand reap a made-up process table and a kill that
// records, and never signal a real process.
type system struct {
	table func() (map[int]psRow, error)
	kill  func(pid int) error
	alive func(pid int) bool
	// grace is how long reap lets the leftovers exit on their own, and then
	// lets a kill take, before it decides.
	grace time.Duration
}

func liveSystem(ps string) system {
	return system{
		table: func() (map[int]psRow, error) { return readProcessTable(ps) },
		kill:  func(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) },
		alive: pidAlive,
		grace: time.Second,
	}
}

// reap lists the agent's processes still alive after its tmux server was
// killed, and kills them. A process is killed only when it is still the
// process the tracker adopted (update returns no other), is not pid 1 or
// below, the probe itself or its parent, and the set is no larger than
// maxLeftoverKills. Each entry says whether it was killed and, if not, why;
// a process that exits on its own before its kill is not listed. An error
// means teardown could not read what was left, or refused to kill
// it; the probe then exits non-zero.
func reap(t *tracker, sys system, rel func(string) string) ([]Leftover, error) {
	rows, err := outliving(t, sys)
	if err != nil {
		return nil, err
	}
	out := make([]Leftover, len(rows))
	for i, r := range rows {
		out[i] = Leftover{PID: r.PID, PPID: r.PPID, PGID: r.PGID, Comm: rel(r.Comm), Args: rel(r.Args)}
	}
	if len(rows) > maxLeftoverKills {
		why := fmt.Sprintf("teardown killed none of the %d processes that outlived the session: more than the %d a probed agent plausibly leaves means the tracker adopted processes that are not the agent's", len(rows), maxLeftoverKills)
		for i := range out {
			out[i].NotKilled = why
		}
		return out, errors.New(why)
	}
	var sent []int
	exited := make([]bool, len(rows))
	for i := range out {
		signalled, gone := sendKill(&out[i], sys)
		if signalled {
			sent = append(sent, i)
		}
		exited[i] = gone
	}
	recordKills(out, sent, sys)
	listed := out[:0]
	for i, l := range out {
		if !exited[i] {
			listed = append(listed, l)
		}
	}
	return listed, nil
}

// outliving returns the agent's processes that are still alive once sys.grace
// has passed, or none as soon as a sample finds none.
func outliving(t *tracker, sys system) ([]psRow, error) {
	for deadline := time.Now().Add(sys.grace); ; {
		table, err := sys.table()
		if err != nil {
			return nil, fmt.Errorf("teardown could not read the process table, so what the agent left running is unknown: %w", err)
		}
		rows := t.update(table)
		if len(rows) == 0 || !time.Now().Before(deadline) {
			return rows, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// sendKill sends one leftover its SIGKILL. It reports whether the signal was
// sent and whether the process had already exited; when neither, NotKilled
// says why.
func sendKill(l *Leftover, sys system) (signalled, exited bool) {
	if !killable(l.PID) {
		l.NotKilled = "pid 1 or below, the probe itself or its parent: never signalled"
		return false, false
	}
	err := sys.kill(l.PID)
	if err == nil {
		return true, false
	}
	// No such process: it exited between the last sample and this
	// kill. A process outliving's samples saw exit is not listed, so
	// neither is this one, rather than read as one teardown failed to
	// kill (#2260, a fake daemon's `sleep 1`).
	if errors.Is(err, syscall.ESRCH) {
		return false, true
	}
	l.NotKilled = "SIGKILL failed: " + err.Error()
	return false, false
}

// recordKills lets the kills take for up to sys.grace, then records for each
// leftover that was signalled, by its index in sent, whether it is gone.
func recordKills(out []Leftover, sent []int, sys system) {
	stillAlive := func(i int) bool { return sys.alive(out[i].PID) }
	for deadline := time.Now().Add(sys.grace); slices.ContainsFunc(sent, stillAlive) && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
	}
	for _, i := range sent {
		if stillAlive(i) {
			out[i].NotKilled = "SIGKILL sent, but the pid still existed afterwards: a zombie its parent has not reaped, or a process the signal did not end"
		} else {
			out[i].Killed = true
		}
	}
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

// newBase creates the isolated directory a probe phase runs in, with the named
// subdirectories, under /tmp: a short path, because Unix socket paths are
// capped at 104 bytes on macOS and both phases put a tmux socket in it.
func newBase(subdirs ...string) (string, error) {
	base, err := os.MkdirTemp("/tmp", "ofp-")
	if err != nil {
		return "", fmt.Errorf("create the isolated base: %w", err)
	}
	for _, d := range subdirs {
		if err := os.Mkdir(filepath.Join(base, d), 0o700); err != nil {
			_ = os.RemoveAll(base)
			return "", fmt.Errorf("create %s: %w", d, err)
		}
	}
	return base, nil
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

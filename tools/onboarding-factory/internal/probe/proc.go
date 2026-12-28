package probe

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// psRow is one process from the process table. Start is ps's lstart, the
// time the process started, read under LC_ALL=C (a fixed five-field form,
// "Thu Dec 17 14:52:56 2026"). With the pid it identifies a process: exec
// keeps both, and a pid the system hands to a new process gets a new one.
type psRow struct {
	PID, PPID, PGID int
	Start           string
	Comm, Args      string
}

// readProcessTable reads every process with two ps calls joined by pid. One
// call cannot carry both names: ps truncates a comm column that is not the
// last one to 16 characters (measured with `ps -axww -o
// pid=,ppid=,pgid=,comm=,args=` on macOS, where /usr/libexec/UserEventAgent
// printed as /usr/libexec/Use), and a comm can hold spaces, so it has to be the
// last column of its own call. A pid present in only one of the two answers
// started or exited between them and keeps the fields it has. -A and -o are
// POSIX. -ww lifts the args width limit on macOS's BSD ps; that it does the
// same for procps ps, and that procps prints lstart in the same five fields
// under LC_ALL=C, is from its manual, not a run — no gating CI job runs these
// tests on Linux.
func readProcessTable(ps string) (map[int]psRow, error) {
	// The two calls are independent until the join, so they run together: a
	// sample then spends one ps call's time of the poll, not two.
	type psOut struct {
		out string
		err error
	}
	argsCh := make(chan psOut, 1)
	go func() {
		out, err := runPS(ps, "-A", "-ww", "-o", "pid=,args=")
		argsCh <- psOut{out, err}
	}()
	structure, err := runPS(ps, "-A", "-o", "pid=,ppid=,pgid=,lstart=,comm=")
	args := <-argsCh
	if err != nil {
		return nil, err
	}
	rows := map[int]psRow{}
	for _, line := range strings.Split(structure, "\n") {
		f, rest := splitFields(line, 8)
		if len(f) < 8 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		pgid, err3 := strconv.Atoi(f[2])
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		rows[pid] = psRow{PID: pid, PPID: ppid, PGID: pgid, Start: strings.Join(f[3:8], " "), Comm: rest}
	}
	if len(rows) == 0 {
		return nil, errors.New("ps listed no processes; the process tree cannot be read")
	}
	if args.err != nil {
		return nil, args.err
	}
	for _, line := range strings.Split(args.out, "\n") {
		f, rest := splitFields(line, 1)
		if len(f) < 1 {
			continue
		}
		pid, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		if r, ok := rows[pid]; ok {
			r.Args = rest
			rows[pid] = r
		}
	}
	return rows, nil
}

func runPS(ps string, args ...string) (string, error) {
	out, err := boundedOutput(callTimeout, append(os.Environ(), "LC_ALL=C"), false, ps, args...)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", ps, strings.Join(args, " "), err)
	}
	return string(out), nil
}

// callTimeout bounds every tmux and ps call the probe makes, so one that hangs
// fails that call rather than holding the probe, and its teardown, with it.
const callTimeout = 10 * time.Second

// boundedOutput runs bin with args in env and returns its stdout, or stdout
// and stderr together when combined, giving up after timeout. WaitDelay bounds
// the wait should the program, or a stub, leave the output pipe open after it
// exits.
func boundedOutput(timeout time.Duration, env []string, combined bool, bin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...) // #nosec G204 -- bin is ps from the trusted system directories or the tmux the operator names (--tmux); the arguments are the probe's own.
	cmd.Env = env
	cmd.WaitDelay = 5 * time.Second
	if combined {
		return cmd.CombinedOutput()
	}
	return cmd.Output()
}

// splitFields returns the first n whitespace-separated fields of line and the
// rest of it with its inner spacing kept.
func splitFields(line string, n int) ([]string, string) {
	var fields []string
	s := line
	for len(fields) < n {
		s = strings.TrimLeft(s, " \t")
		if s == "" {
			return fields, ""
		}
		end := strings.IndexAny(s, " \t")
		if end < 0 {
			return append(fields, s), ""
		}
		fields = append(fields, s[:end])
		s = s[end:]
	}
	return fields, strings.TrimSpace(s)
}

// tracker decides which processes belong to the probed agent: the pane's
// process, everything descended from it, and every process in the process
// group the pane's process leads. The group rule keeps in view what the agent
// starts and orphans as it exits (reparented to pid 1) without a session of
// its own: a flusher, an uploader, a server. Under a real tmux the pane's
// process leads its group: a live probe of claude 2.1.351 listed it with pgid
// equal to its pid, and so did a pane that ran ps on itself under tmux 3.8a.
// A pane process that a sample showed in a group it does not lead shares that
// group with whatever started it, so the rule is off for it. One that no
// sample saw at all, because it exited first, is taken to lead the group its
// pid names: only it can have made a group with that id (setpgid and setsid
// make a group whose id is the leader's pid, by their POSIX definitions, read
// not run), so where no such group exists the rule adopts nothing.
//
// A pid, once a member, stays one for the rest of the probe, so a child that
// outlives its parent is still listed (the live bash probe listed its
// `sleep 20` after bash exited, reparented to pid 1). A member is its pid and
// its start time, never the pid alone: a member that exits leaves its pid
// behind, and the system can hand that pid to an unrelated process. Such a
// process is not reported, adopts no children for the tracker, and is never
// killed.
//
// The group's id is the pane process's pid, and that pid too can be handed
// out again once the process and its group are gone. POSIX forbids reissuing
// a pid while a group with that id has a process in it. So once a sample finds
// the pane process gone, a process joins through the group while a member the
// tracker holds is still in it (groupHeld: the group cannot have been handed
// out again, which is 5f489352d's rule), or if it started no later than the
// whole second that sample was taken in (startedInTime). That is as close to
// "before the sample" as lstart can tell. One that started in a later second,
// and that a sample first lists when no member holds the group, may belong to
// a new group under the same id, and is refused even when it is the agent's
// (an uploader an exit hook starts as it exits, two seconds after the agent
// was found gone, and that no sample lists before the hook is gone; the
// review of 6ceef1607 ran this case: listed []). The tracker does not
// try to catch a pid handed out again between the pane process's exit and the
// end of the second of the sample that found it gone: a window of one process
// sample interval plus under a second.
type tracker struct {
	root     int
	rootPGID int
	seenRoot bool
	// goneAt is when the first sample that did not hold the pane process was
	// taken; zero while it lives.
	goneAt time.Time
	now    func() time.Time
	// members maps each member pid to its start time when it joined.
	members map[int]string
}

func newTracker(root int) *tracker {
	return &tracker{root: root, members: map[int]string{root: ""}, now: time.Now}
}

// leads reports whether the pane process leads its own group: a sample saw it
// do so, or none saw it at all.
func (t *tracker) leads() bool { return !t.seenRoot || t.rootPGID == t.root }

// update adds the new members it finds in table and returns every member
// present in it that is still the process that joined, ordered by pid. A root
// of pid 1 or below tracks nothing: `ps -A` lists pid 0 (kernel_task) on
// macOS, and launchd and every process on the machine descend from it, so
// such a root would adopt them all — and the probe's teardown kills its
// members.
func (t *tracker) update(table map[int]psRow) []psRow {
	if t.root <= 1 {
		return nil
	}
	r, ok := table[t.root]
	if ok && !t.seenRoot && t.goneAt.IsZero() {
		t.seenRoot, t.rootPGID = true, r.PGID
		t.members[t.root] = r.Start
	}
	if t.goneAt.IsZero() && (!ok || !t.stillOurs(r)) {
		t.goneAt = t.now()
	}
	t.adoptRelated(table)
	var out []psRow
	for pid := range t.members {
		if r, ok := table[pid]; ok && t.stillOurs(r) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out
}

// adoptRelated makes a member of every process in table related to one,
// going over the table again until no process joins: a member's child can
// come before the member in the map's order.
func (t *tracker) adoptRelated(table map[int]psRow) {
	held := t.groupHeld(table)
	for grew := true; grew; {
		grew = false
		for pid, r := range table {
			if _, ok := t.members[pid]; ok {
				continue
			}
			if t.related(r, table, held) {
				t.members[pid] = r.Start
				grew = true
			}
		}
	}
}

// related reports whether r is the child of a member that is itself still
// the process that joined, or a process in the group the pane process leads
// while a member holds that group (held) or that started while the group was
// the agent's.
func (t *tracker) related(r psRow, table map[int]psRow, held bool) bool {
	if r.PID <= 1 {
		return false
	}
	if _, ok := t.members[r.PPID]; ok && r.PPID != r.PID {
		if parent, ok := table[r.PPID]; ok && t.stillOurs(parent) {
			return true
		}
	}
	return t.leads() && r.PGID == t.root && (held || t.startedInTime(r))
}

// groupHeld reports whether a process that was a member before this sample is
// in table, is still the process that joined, and is in the group the pane
// process leads: while one is, that group's id cannot have been handed out
// again.
func (t *tracker) groupHeld(table map[int]psRow) bool {
	for pid := range t.members {
		if r, ok := table[pid]; ok && r.PGID == t.root && t.stillOurs(r) {
			return true
		}
	}
	return false
}

// lstartLayout is ps's lstart under LC_ALL=C as readProcessTable keeps it:
// its five fields joined by single spaces ("Thu Dec 3 14:52:56 2026").
const lstartLayout = "Mon Jan 2 15:04:05 2006"

// startedInTime reports whether r started no later than the whole second in
// which the sample that first found the pane process gone was taken; while the
// pane process lives it holds its group's id, so every process in the group
// is the agent's. lstart truncates to the second (the review of 54a9d72a4
// measured it on macOS: five spawns at about .70 past a second each read back
// as that second), so a process that started before the sample always passes,
// and so does one that started later in the sample's own second: under a
// second late, never more. A start time that does not parse is refused: a
// comparison that cannot be made adopts nothing.
func (t *tracker) startedInTime(r psRow) bool {
	if t.goneAt.IsZero() {
		return true
	}
	start, err := time.ParseInLocation(lstartLayout, r.Start, time.Local)
	return err == nil && !start.After(t.goneAt)
}

// stillOurs reports whether a member pid in a fresh table is still the process
// the probe tracked: same pid, same start time. A row with no start time
// matches nothing. It needs no pid floor of its own: update refuses a root of
// 1 or below and related never adopts one, so no such pid is a member, and
// teardown's killable refuses them again before any signal.
func (t *tracker) stillOurs(r psRow) bool {
	start, ok := t.members[r.PID]
	return ok && start != "" && start == r.Start
}

// Process is one member of the agent's process tree during one action.
type Process struct {
	PID  int    `json:"pid"`
	PPID int    `json:"ppid"`
	PGID int    `json:"pgid"`
	Comm string `json:"comm"`
	Args string `json:"args"`
	// FirstSeenMS is when the sample that first listed it was taken, in ms
	// from the action's start.
	FirstSeenMS int64 `json:"first_seen_ms"`
	AliveAtEnd  bool  `json:"alive_at_end"`
}

// processLog folds the samples taken during one action.
type processLog struct {
	t0    time.Time
	index map[int]int
	out   []Process
	rel   func(string) string
}

func newProcessLog(t0 time.Time, rel func(string) string) *processLog {
	return &processLog{t0: t0, index: map[int]int{}, rel: rel}
}

func (p *processLog) add(rows []psRow, at time.Time) {
	for _, r := range rows {
		if i, ok := p.index[r.PID]; ok {
			p.out[i].PPID, p.out[i].Args = r.PPID, p.rel(r.Args)
			continue
		}
		p.index[r.PID] = len(p.out)
		p.out = append(p.out, Process{
			PID: r.PID, PPID: r.PPID, PGID: r.PGID, Comm: p.rel(r.Comm), Args: p.rel(r.Args),
			FirstSeenMS: ms(at.Sub(p.t0)),
		})
	}
}

// final records the last sample of the action: a process in it is alive at
// the action's end.
func (p *processLog) final(rows []psRow, at time.Time) []Process {
	p.add(rows, at)
	alive := map[int]bool{}
	for _, r := range rows {
		alive[r.PID] = true
	}
	out := append([]Process(nil), p.out...)
	for i := range out {
		out[i].AliveAtEnd = alive[out[i].PID]
	}
	return out
}

// pidAlive reports whether pid exists. EPERM means it exists under another
// user, which is still alive.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// herdrpane.go resolves a herdr pane for an agent process whose own
// environment cannot be read (#1934).
//
// launcherFromEnv takes HERDR_PANE_ID from the agent process's environment,
// which on darwin comes from sysctl(kern.procargs2). A Node-based agent that
// sets process.title overwrites the contiguous argv+env region that call
// exposes, so the read comes back empty and the session gets no pane — while
// the same session's state, cwd and adapter are observed normally. Measured on
// herdr 0.8.0 with pi (a `/usr/bin/env node` script): `ps eww` shows 0
// environment variables for the pi process and a full environment for a
// compiled agent (claude, opencode) in a neighbouring pane.
//
// The ancestry fallback cannot recover it either. Walking up from such a
// process reaches the pane's shell, whose environment is equally unreadable,
// and then the herdr *server*, which knows the session but not the pane.
//
// So the pane is asked for, from the one process that certainly knows it.
// herdr's control socket speaks the same newline-delimited JSON-RPC its own
// pi extension uses (~/.pi/agent/extensions/herdr-agent-state.ts sends
// {"id","method":"pane.report_agent","params":{...}} over HERDR_SOCKET_PATH),
// and answers `pane.list` and `pane.process_info` on the same connection.
//
// This is a socket read rather than a shellout on purpose: it needs no herdr
// binary on the daemon's PATH, and it does not consume the probe budget that
// probecount.go accounts for.
package processlifecycle

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"time"

	"irrlicht/core/domain/session"
)

// herdrSessionsDirFn locates herdr's per-session state directories. A variable
// so tests can point it at a fixture tree; production takes the documented
// layout, which herdrClientLogPath already assumes elsewhere in this package.
var herdrSessionsDirFn = defaultHerdrSessionsDir

func defaultHerdrSessionsDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "herdr", "sessions")
}

// herdrDialTimeout bounds one request end to end. The socket is local and the
// server answers from memory, so this is a liveness bound rather than a
// latency budget: a herdr that has stopped leaves its socket file behind, and
// without a deadline the connect would block on it.
const herdrDialTimeout = 2 * time.Second

// herdrPane is the subset of herdr's `pane.list` entries this file reads.
type herdrPane struct {
	PaneID        string `json:"pane_id"`
	CWD           string `json:"cwd"`
	ForegroundCWD string `json:"foreground_cwd"`
}

// herdrProcessInfo is the subset of `pane.process_info` this file reads.
type herdrProcessInfo struct {
	ShellPID            int `json:"shell_pid"`
	ForegroundProcesses []struct {
		PID int `json:"pid"`
	} `json:"foreground_processes"`
}

// herdrPaneForPID returns the pane displaying pid and the socket it was found
// on, plus whether the lookup actually ran.
//
// The third return is #1485's distinction applied here: "no herdr is running"
// and "herdr is running and this process is not in one of its panes" are both
// legitimate no-answers, but "the socket refused us" is not evidence of
// either, and a caller that overwrites a known launcher must be able to tell
// them apart. probed is true only when at least one socket answered.
func herdrPaneForPID(ctx context.Context, pid int, cwd string) (paneID, socketPath string, probed bool) {
	if pid <= 0 {
		return "", "", false
	}
	for _, sock := range herdrSocketPaths() {
		pane, answered := paneOnSocket(ctx, sock, pid, cwd)
		if !answered {
			// This socket did not answer. Others still might, so keep going
			// rather than reporting a failed probe for the whole lookup.
			continue
		}
		probed = true
		if pane != "" {
			return pane, sock, true
		}
	}
	return "", "", probed
}

// paneOnSocket asks one herdr server which of its panes holds pid, and reports
// whether that server answered at all.
//
// The two returns are independent on purpose: ("", true) is a server that
// answered and does not hold the process, which is evidence; ("", false) is a
// server that could not be reached, which is not.
//
// One herdrDialTimeout bounds all of it, not each request: PID discovery holds
// the PIDManager's assignMu while it waits for this. The number of panes is not
// bounded. It was, at 8, and in a directory with more panes an agent in a new
// one got no pane (#2374). Asking took 0.3 to 0.6 ms per pane, over the 11
// panes of a herdr 0.8.0 on 2027-01-01.
//
// That server's pane.list named older panes first, and the process asked about
// is mostly a new one, so the list is walked from its end.
func paneOnSocket(ctx context.Context, socketPath string, pid int, cwd string) (paneID string, answered bool) {
	ctx, cancel := context.WithTimeout(ctx, herdrDialTimeout)
	defer cancel()
	panes, ok := herdrPanes(ctx, socketPath)
	if !ok {
		return "", false
	}
	for _, pane := range slices.Backward(panes) {
		if !paneMatchesCWD(pane, cwd) {
			continue
		}
		info, ok := herdrPaneProcessInfo(ctx, socketPath, pane.PaneID)
		if !ok {
			continue
		}
		if processInfoNames(info, pid) {
			return pane.PaneID, true
		}
	}
	return "", true
}

// HerdrInstalled reports whether a herdr server has its control socket on this
// machine: one of the named sessions, or the default one, which has its state one
// directory up. It looks at names only and connects to nothing.
func HerdrInstalled() bool {
	dir := herdrSessionsDirFn()
	if dir == "" {
		return false
	}
	if len(herdrSocketPaths()) > 0 {
		return true
	}
	_, err := os.Lstat(filepath.Join(filepath.Dir(dir), "herdr.sock"))
	return err == nil
}

// herdrSocketPaths lists the control sockets of every herdr server with state
// on this machine, in a stable order.
//
// Sorted because filepath.Glob's order is documented as sorted and the result
// feeds a first-match loop: an unstable order would make which pane is found
// depend on directory iteration when two servers somehow claim one pid, and a
// non-deterministic answer is worse than a wrong one because it cannot be
// reproduced from a bug report.
func herdrSocketPaths() []string {
	dir := herdrSessionsDirFn()
	if dir == "" {
		return nil
	}
	matches, err := filepath.Glob(filepath.Join(dir, "*", "herdr.sock"))
	if err != nil {
		// Only ErrBadPattern, which the literal above cannot produce.
		return nil
	}
	return matches
}

// paneMatchesCWD reports whether a pane is worth asking about for a session in
// cwd.
//
// Both of the pane's directories count, because they answer different
// questions and either can be the match: `cwd` is where the pane's shell sits,
// `foreground_cwd` where its running process does. They agree for an agent
// started in place and diverge when it was started after a cd.
//
// An unknown cwd matches everything rather than nothing. A session whose
// directory irrlicht cannot read is exactly the case where a bounded scan is
// still better than giving up.
//
// cwd is used ONLY to choose which panes to ask about. It is never the answer:
// two sessions can share a working directory, so the pane is decided by an
// exact pid match against pane.process_info. That distinction is the whole
// reason this resolves rather than guesses.
func paneMatchesCWD(p herdrPane, cwd string) bool {
	if cwd == "" {
		return true
	}
	return p.CWD == cwd || p.ForegroundCWD == cwd
}

// processInfoNames reports whether pid is the pane's foreground process or its
// shell.
//
// The shell is included because a pane whose agent has exited leaves the shell
// in the foreground, and a session observed in that instant still belongs to
// that pane. Matching only the foreground process would drop the pane exactly
// while the session is ending, which is when its identity is most likely to be
// read.
func processInfoNames(info herdrProcessInfo, pid int) bool {
	if info.ShellPID == pid {
		return true
	}
	for _, p := range info.ForegroundProcesses {
		if p.PID == pid {
			return true
		}
	}
	return false
}

func herdrPanes(ctx context.Context, socketPath string) ([]herdrPane, bool) {
	var payload struct {
		Panes []herdrPane `json:"panes"`
	}
	if !herdrRequest(ctx, socketPath, herdrCall{method: "pane.list"}, &payload) {
		return nil, false
	}
	return payload.Panes, true
}

func herdrPaneProcessInfo(ctx context.Context, socketPath, paneID string) (herdrProcessInfo, bool) {
	var payload struct {
		ProcessInfo herdrProcessInfo `json:"process_info"`
	}
	call := herdrCall{method: "pane.process_info", params: map[string]any{"pane_id": paneID}}
	if !herdrRequest(ctx, socketPath, call, &payload) {
		return herdrProcessInfo{}, false
	}
	return payload.ProcessInfo, true
}

// herdrCall is one request's method and parameters, kept together so the
// request path takes a subject rather than a list of loose arguments.
type herdrCall struct {
	method string
	params map[string]any
}

// herdrRequest sends one JSON-RPC call and decodes the `result` member of the
// single line that comes back.
//
// Returns false for every failure — no such socket, nothing listening, a
// timeout, a protocol error, an error member instead of a result. The caller
// distinguishes only "answered" from "did not", because none of those failures
// is evidence about which pane a process is in. An error member is also passed
// to noteHerdrRefusal: it is the one failure that says the daemon asked wrongly.
func herdrRequest(ctx context.Context, socketPath string, call herdrCall, out any) bool {
	conn, ok := dialHerdr(ctx, socketPath)
	if !ok {
		return false
	}
	defer func() { _ = conn.Close() }()

	if !writeCall(conn, call) {
		return false
	}
	ok, refusedWith := readResult(conn, out)
	if refusedWith != "" {
		noteHerdrRefusal(socketPath, call.method, refusedWith)
	}
	return ok
}

// dialHerdr opens the control socket with a deadline already applied to the
// whole exchange, so neither the connect nor the read can outlive it.
func dialHerdr(ctx context.Context, socketPath string) (net.Conn, bool) {
	deadline := time.Now().Add(herdrDialTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	dialer := net.Dialer{Deadline: deadline}
	conn, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, false
	}
	if err := conn.SetDeadline(deadline); err != nil {
		_ = conn.Close()
		return nil, false
	}
	return conn, true
}

// writeCall sends call as one line. params is always there, as an empty object
// when the call has none: herdr 0.8.0 answers a request without it with
// invalid_request, also for pane.list, which takes no parameter (#2374).
func writeCall(conn net.Conn, call herdrCall) bool {
	params := call.params
	if params == nil {
		params = map[string]any{}
	}
	body, err := json.Marshal(map[string]any{
		"id": "irrlicht:" + call.method, "method": call.method, "params": params,
	})
	if err != nil {
		return false
	}
	_, err = conn.Write(append(body, '\n'))
	return err == nil
}

// readResult decodes one response envelope and unmarshals its result into out.
// refusedWith is the error code when the server sent an error instead.
//
// A streaming decoder rather than a read-to-EOF because the server keeps the
// connection open for further requests, so EOF would only arrive at the
// deadline.
func readResult(conn net.Conn, out any) (ok bool, refusedWith string) {
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.NewDecoder(conn).Decode(&envelope); err != nil {
		return false, ""
	}
	if len(envelope.Result) == 0 {
		return false, envelope.Error.Code
	}
	return json.Unmarshal(envelope.Result, out) == nil, ""
}

// adoptHerdrPane fills in a launcher's herdr pane when the environment read
// could not, leaving everything else alone.
//
// A no-op for a session whose environment named a herdr or tmux pane: the
// environment is the more direct evidence, and this is the fallback. A tmux
// session would otherwise pay on every liveness sweep for a scan that cannot
// find it.
//
// The socket path is adopted alongside the pane id because they are one fact.
// clientHostFor needs both to reach the herdr client, and a pane id without its
// socket would name the pane while leaving #1350's focus path unable to use it.
//
// Two sources, tried in order of how directly each knows the answer (#1936):
//
//   - What the process reported about ITSELF, if it can. That is the pane
//     rather than a pane whose process list matches, and confirming it is one
//     request against a known socket and pane. See herdrselfreport.go.
//   - Otherwise the scan, which asks every herdr server for its panes and
//     narrows by working directory. It is what covers every agent that runs no
//     irrlicht extension, which today is every Node agent except pi.
//
// What the scan found is remembered like a report, so the liveness sweeps that
// follow confirm that pane with one request and do not scan again.
//
// Only pi can report, and only at the end of a turn, so the scan is how every
// session with an unreadable environment is found at first. The report removes its
// failure mode of a working directory that no longer matches the pane's. A scan
// that finds nothing is not repeated, and pi's report at the end of the turn is
// then the next chance.
func adoptHerdrPane(l *session.Launcher, pid int) {
	if l == nil || l.HerdrPaneID != "" || l.TmuxPane != "" {
		return
	}
	ctx := context.Background()
	if pane, socketPath, ok := selfReportedPane(ctx, pid); ok {
		l.HerdrPaneID = pane
		l.HerdrSocketPath = socketPath
		return
	}
	pane, socketPath, probed := herdrPaneForPID(ctx, pid, cwdForPaneMatch(pid))
	if !probed || pane == "" {
		return
	}
	l.HerdrPaneID = pane
	l.HerdrSocketPath = socketPath
	RememberHerdrPane(pid, pane, socketPath)
}

// cwdForPaneMatch reads the process's working directory to narrow which panes
// are asked about, and returns "" when it cannot.
//
// "" is not a failure here: paneMatchesCWD treats it as "do not filter" and
// falls back to the bounded scan, which still decides by pid. Reading through
// the osProc seam rather than shelling out keeps this off the probe budget,
// matching how discovery.go reads a pid's directory.
func cwdForPaneMatch(pid int) string {
	dir, err := osProc.CWDOf(pid)
	if err != nil {
		return ""
	}
	return dir
}

package probe

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"irrlicht/core/pkg/daemonaddr"
)

// session is the one tmux session a probe runs, on a tmux server of its own:
// the socket lives in the probe's base directory, so the probe never talks to
// the operator's tmux server or a driver's, and that server starts with the
// probe's scrubbed environment rather than one an earlier client gave it.
type session struct {
	bin     string
	socket  string
	env     []string
	timeout time.Duration
}

const sessionName = "ofp"

// tmuxConf is the server's whole configuration. remain-on-exit keeps a pane
// whose process exited, with its text: without it the session, and the server,
// go with the process, and an agent that prints why it cannot start and exits
// leaves nothing to read (measured with tmux 3.8a: every later call failed
// with "no server running"). default-terminal pins the TERM the pane gets.
const tmuxConf = "set -g remain-on-exit on\nset -g default-terminal screen-256color\n"

func (s session) run(args ...string) (string, error) {
	timeout := s.timeout
	if timeout <= 0 {
		timeout = callTimeout
	}
	out, err := boundedOutput(timeout, s.env, true, s.bin, append([]string{"-S", s.socket}, args...)...)
	if err != nil {
		return string(out), fmt.Errorf("tmux %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// start launches argv in a detached session whose working directory is cwd,
// on a server configured by conf alone. The agent's environment travels in
// the environment, never on a command line, where any user's ps can read it:
// tmux copies the environment of the process that starts its server into the
// server's global environment, a pane inherits that, and this call starts the
// server with s.env. tmux adds its own to every pane: measured with tmux 3.8a,
// `env | sort` in such a pane also listed TMUX, TMUX_PANE, TERM_PROGRAM,
// TERM_PROGRAM_VERSION and COLORTERM.
//
// It returns the pane's pid as new-session prints it (-P -F '#{pane_pid}'),
// or 0 when it printed none. tmux prints it for a pane whose process has
// already exited too, whose #{pane_pid} then reads empty: measured with tmux
// 3.8a, `new-session -d -P -F '#{pane_pid}' -- /usr/bin/true` printed the pid
// (the review of 5f489352d), and a pane that ran ps on itself listed itself
// under the pid printed.
func (s session) start(cwd, conf string, argv []string) (int, error) {
	args := []string{"-f", conf, "new-session", "-d", "-P", "-F", "#{pane_pid}", "-s", sessionName, "-x", "200", "-y", "50", "-c", cwd, "--"}
	out, err := s.run(append(args, argv...)...)
	if err != nil {
		return 0, err
	}
	if pid, perr := strconv.Atoi(strings.TrimSpace(out)); perr == nil && pid > 1 {
		return pid, nil
	}
	return 0, nil
}

// panePID polls tmux for the pane's process until it reports one, reports the
// pane dead, or timeout passes. A pane whose process already exited has no
// pid (#{pane_pid} is empty for it under tmux 3.8a); dead says so.
func (s session) panePID(timeout time.Duration) (pid int, dead bool, why string) {
	deadline := time.Now().Add(timeout)
	for {
		out, err := s.run("display-message", "-p", "-t", sessionName, "#{pane_dead}:#{pane_pid}")
		if err != nil {
			why = err.Error()
		} else {
			flag, p, _ := strings.Cut(strings.TrimSpace(out), ":")
			if flag == "1" {
				return 0, true, ""
			}
			if n, perr := strconv.Atoi(p); perr == nil && n > 0 {
				return n, false, ""
			}
			why = fmt.Sprintf("display-message printed %q", strings.TrimSpace(out))
		}
		if time.Now().After(deadline) {
			return 0, false, why
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// paneEnd is how the pane's process ended, as tmux reports it.
type paneEnd struct {
	dead   bool
	status *int
	signal string
}

// deadStatus reports whether the pane's process has exited and how. A pane
// tmux reports dead has exited whatever its other two fields hold: tmux 3.8a
// leaves #{pane_dead_status} empty for a process a signal ended and names the
// signal in #{pane_dead_signal} (measured: a pane that ran `kill -KILL $$`
// read `dead=1 status=[] signal=[kill]`). A failed call reads as a live pane,
// so an exit after the last poll then goes unrecorded.
func (s session) deadStatus() paneEnd {
	out, err := s.run("display-message", "-p", "-t", sessionName, "#{pane_dead}:#{pane_dead_status}:#{pane_dead_signal}")
	if err != nil {
		return paneEnd{}
	}
	f := strings.SplitN(strings.TrimSpace(out), ":", 3)
	if f[0] != "1" {
		return paneEnd{}
	}
	end := paneEnd{dead: true}
	if len(f) > 1 {
		if n, perr := strconv.Atoi(f[1]); perr == nil {
			end.status = &n
		}
	}
	if len(f) > 2 {
		end.signal = f[2]
	}
	return end
}

func (s session) sendLiteral(text string) error {
	_, err := s.run("send-keys", "-t", sessionName, "-l", "--", text)
	return err
}

// sendKeys sends space-separated tmux key names ("Enter", "C-c", "C-d C-d") in
// one send-keys call, so keys that must arrive together do.
func (s session) sendKeys(keys string) error {
	names := strings.Fields(keys)
	if len(names) == 0 {
		return nil
	}
	_, err := s.run(append([]string{"send-keys", "-t", sessionName}, names...)...)
	return err
}

// paneTail returns the last n lines of the pane, its scrollback included, with
// each run of blank lines folded into one. The scrollback matters for a dead
// pane: tmux 3.8a's capture of the visible screen of one had lost the first
// line the process printed, which `-S -` kept.
func (s session) paneTail(n int) string {
	out, err := s.run("capture-pane", "-p", "-S", "-", "-t", sessionName)
	if err != nil {
		return "(no pane: " + err.Error() + ")"
	}
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimRight(l, " \t")
		if l == "" && (len(lines) == 0 || lines[len(lines)-1] == "") {
			continue
		}
		lines = append(lines, l)
	}
	return tail(strings.Join(lines, "\n"), n)
}

func (s session) kill() {
	_, _ = s.run("kill-server")
}

// ReservedEnv names the variables the probe sets itself, for the agent in
// scrubbedEnv or for the driver in RunSmoke. --pass-env refuses them.
var ReservedEnv = []string{"HOME", "TMPDIR", "TERM", "HERDR_SESSION", "TMUX_TMPDIR", daemonaddr.EnvBindAddr}

// scrubbedEnv is the environment the probe gives the agent, the tmux server
// and the driver: the variables a CLI needs to find its tools and render, an
// isolated HOME and TMPDIR, and nothing of the caller's. The probe itself
// usually runs inside an agent session, whose own variables (CLAUDECODE,
// CLAUDE_CONFIG_DIR, CODEX_HOME, XDG_* pointing at the real home, tokens)
// would otherwise reach the probed agent and send it to the real
// configuration. passEnv names caller variables to hand through on purpose,
// such as an API key the operator chooses to give the probed agent; a name in
// ReservedEnv is dropped, so passEnv can never point the agent back at the
// caller's HOME.
func scrubbedEnv(home, tmp string, passEnv []string) []string {
	env := []string{
		"HOME=" + home,
		"TMPDIR=" + tmp,
		"TERM=screen-256color",
		"HERDR_SESSION=qa-none",
	}
	for _, k := range append([]string{"PATH", "LANG", "LC_ALL", "LC_CTYPE", "USER", "LOGNAME", "SHELL"}, passEnv...) {
		if slices.Contains(ReservedEnv, k) {
			continue
		}
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

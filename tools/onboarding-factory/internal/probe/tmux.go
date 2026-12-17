package probe

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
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

// tmuxCallTimeout bounds every tmux call, so a tmux that hangs fails that call
// rather than holding the probe, and its teardown, with it.
const tmuxCallTimeout = 10 * time.Second

// tmuxConf is the server's whole configuration. remain-on-exit keeps a pane
// whose process exited, with its text: without it the session, and the server,
// go with the process, and an agent that prints why it cannot start and exits
// leaves nothing to read (measured with tmux 3.8a: every later call failed
// with "no server running"). default-terminal pins the TERM the pane gets.
const tmuxConf = "set -g remain-on-exit on\nset -g default-terminal screen-256color\n"

func (s session) run(args ...string) (string, error) {
	timeout := s.timeout
	if timeout <= 0 {
		timeout = tmuxCallTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.bin, append([]string{"-S", s.socket}, args...)...) // #nosec G204 -- the operator names the tmux binary (--tmux); the arguments are the probe's own.
	cmd.Env = s.env
	// WaitDelay bounds the wait should a tmux, or a stub, leave our output
	// pipe open after it exits.
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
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
func (s session) start(cwd, conf string, argv []string) error {
	args := []string{"-f", conf, "new-session", "-d", "-s", sessionName, "-x", "200", "-y", "50", "-c", cwd, "--"}
	_, err := s.run(append(args, argv...)...)
	return err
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

// deadStatus is the exit status of the pane's process once it has exited, or
// nil when the pane is alive or tmux does not say.
func (s session) deadStatus() *int {
	out, err := s.run("display-message", "-p", "-t", sessionName, "#{pane_dead}:#{pane_dead_status}")
	if err != nil {
		return nil
	}
	flag, st, _ := strings.Cut(strings.TrimSpace(out), ":")
	n, perr := strconv.Atoi(st)
	if flag != "1" || perr != nil {
		return nil
	}
	return &n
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
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func (s session) kill() {
	_, _ = s.run("kill-server")
}

// scrubbedEnv is the environment the probe gives the agent, the tmux server
// and the driver: the variables a CLI needs to find its tools and render, an
// isolated HOME and TMPDIR, and nothing of the caller's. The probe itself
// usually runs inside an agent session, whose own variables (CLAUDECODE,
// CLAUDE_CONFIG_DIR, CODEX_HOME, XDG_* pointing at the real home, tokens)
// would otherwise reach the probed agent and send it to the real
// configuration. passEnv names caller variables to hand through on purpose,
// such as an API key the operator chooses to give the probed agent.
func scrubbedEnv(home, tmp string, passEnv []string) []string {
	env := []string{
		"HOME=" + home,
		"TMPDIR=" + tmp,
		"TERM=screen-256color",
		"HERDR_SESSION=qa-none",
	}
	for _, k := range append([]string{"PATH", "LANG", "LC_ALL", "LC_CTYPE", "USER", "LOGNAME", "SHELL"}, passEnv...) {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

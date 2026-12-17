package probe

import (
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
	bin    string
	socket string
	env    []string
}

const sessionName = "ofp"

func (s session) run(args ...string) (string, error) {
	cmd := exec.Command(s.bin, append([]string{"-S", s.socket}, args...)...) // #nosec G204 -- the operator names the tmux binary (--tmux); the arguments are the probe's own.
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

// start launches argv in a detached session whose working directory is cwd.
// The pane runs `env -i <agentEnv> argv…`: a pane inherits the tmux server's
// environment, not the client's (measured and written up in
// tools/onboarding-factory/scripts/lib/agent-home.sh's header), so only an
// explicit env line decides what the agent sees.
func (s session) start(cwd, envBin string, agentEnv, argv []string) error {
	args := []string{"new-session", "-d", "-s", sessionName, "-x", "200", "-y", "50", "-c", cwd, "--", envBin, "-i"}
	args = append(args, agentEnv...)
	args = append(args, argv...)
	_, err := s.run(args...)
	return err
}

// panePID polls tmux for the pane's process until it reports one or timeout
// passes.
func (s session) panePID(timeout time.Duration) (int, string) {
	deadline := time.Now().Add(timeout)
	var last string
	for {
		out, err := s.run("display-message", "-p", "-t", sessionName, "#{pane_pid}")
		if err != nil {
			last = err.Error()
		} else if pid, perr := strconv.Atoi(strings.TrimSpace(out)); perr == nil && pid > 0 {
			return pid, ""
		} else {
			last = fmt.Sprintf("display-message printed %q", strings.TrimSpace(out))
		}
		if time.Now().After(deadline) {
			return 0, last
		}
		time.Sleep(100 * time.Millisecond)
	}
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

// paneTail returns the last n non-empty-trailing lines of the pane.
func (s session) paneTail(n int) string {
	out, err := s.run("capture-pane", "-p", "-t", sessionName)
	if err != nil {
		return "(no pane: " + err.Error() + ")"
	}
	lines := strings.Split(strings.TrimRight(out, "\n \t"), "\n")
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

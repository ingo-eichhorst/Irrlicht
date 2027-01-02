// Package agentcli is what the account readings have in common that a coding
// agent's own program fetches: `agy usage` (issue #2366) and `codex app-server`
// (issue #2380). The program has the login and talks to its provider. This package
// says where Irrlicht looks for it, what it gets from the daemon's environment, and
// that it ends with everything it started.
package agentcli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"irrlicht/core/pkg/pathutil"
	"irrlicht/core/pkg/shellout"
	"irrlicht/core/ports/outbound"
)

// SystemPath is the PATH of a program that needs nothing outside the system's own
// folders. It never gets the daemon's PATH, which others can set.
const SystemPath = "/usr/bin:/bin:/usr/sbin:/sbin"

// Find returns the absolute path of the program name: in the system folders
// pathutil trusts, or else in installerFolder, which is below the home folder and
// where the agent's own installer puts it. It never searches PATH: a program found
// there would be run on the word of whoever set PATH.
func Find(name, installerFolder string) (string, error) {
	if path, err := pathutil.Resolve(name); err == nil {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("agentcli: there is no home folder to look for %s in: %w", name, err)
	}
	path := filepath.Join(home, installerFolder, name)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("agentcli: %s is in none of the places Irrlicht looks for it", name)
	}
	return path, nil
}

// passedOn are the variables a program gets from the daemon's environment when they
// are set: what it needs to find its login, its language and the way to the network.
// Everything else stays behind, an API key among it: with one, the program could
// report on another account than the one it is logged in to.
var passedOn = []string{
	"HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "LC_ALL",
	"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR",
	"DBUS_SESSION_BUS_ADDRESS",
	"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
	"http_proxy", "https_proxy", "all_proxy", "no_proxy",
}

// Environment is the part of env that a program gets, with path for its PATH and
// own, the variables its caller sets.
func Environment(env []string, path string, own ...string) []string {
	kept := append([]string{"PATH=" + path}, own...)
	for _, entry := range env {
		if name, _, _ := strings.Cut(entry, "="); slices.Contains(passedOn, name) {
			kept = append(kept, entry)
		}
	}
	return kept
}

// Command is a run of program in folder, as the leader of a session of its own. So
// it has no terminal to ask in, and when ctx ends, everything it started ends with
// it.
func Command(ctx context.Context, program, folder string, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = folder
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = shellout.WaitDelay
	return cmd
}

// NoCredential is the resolver of a source that needs none: the program has the
// tokens, and Irrlicht never reads them.
type NoCredential struct{}

// Resolve returns the zero Credential.
func (NoCredential) Resolve(context.Context) (outbound.Credential, error) {
	return outbound.Credential{}, nil
}

// Failed is what an AccountQuotaTransport returns for a run that gave no answer.
// detail must repeat nothing that the program printed.
func Failed(reason outbound.QuotaFailureReason, detail string) (outbound.AccountQuotaResponse, error) {
	return outbound.AccountQuotaResponse{}, &outbound.QuotaError{Reason: reason, Detail: detail}
}

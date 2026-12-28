//go:build darwin

package processlifecycle

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// kittyAncestryPID is a thin wrapper returning only the kitty.app PID from
// the ancestry walk, or 0 when kitty is not the host. Used to back-fill
// `KittyPID` for sessions whose own env was unreadable by sysctl —
// Apple-signed binaries like `pi` (Python signed by Apple) and zsh hide
// their env even from non-TCC sysctl reads, so KITTY_PID never makes it
// into the env-derived launcher. Ancestry walking still works because we
// only read ppid + comm, not env.
func kittyAncestryPID(ctx context.Context, pid int) int {
	term, hostPID, _ := resolveHostFromAncestry(ctx, pid, newAncestryReads())
	if term != "kitty" {
		return 0
	}
	return hostPID
}

// kittenPath returns the absolute path of the kitten CLI, or "" if not
// found. Resolved once at package init; the daemon does not pick up newly
// installed kitten without a restart.
var kittenPath = func() string {
	candidates := []string{
		"/Applications/kitty.app/Contents/MacOS/kitten",
		"/usr/local/bin/kitten",
		"/opt/homebrew/bin/kitten",
		os.Getenv("HOME") + "/.local/bin/kitten",
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && info.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}()

// kittySocketCandidates returns the filesystem paths a kitty.app at kittyPID
// might have bound its remote-control socket to, given the canonical
// `listen_on unix:/tmp/kitty-{kitty_pid}` config documented in the user-facing
// setup snippet. Both `/tmp` and `/private/tmp` are listed because macOS
// symlinks the former to the latter and either spelling may appear in
// filesystem listings depending on how kitty resolved it at bind time.
func kittySocketCandidates(kittyPID int) []string {
	if kittyPID <= 0 {
		return nil
	}
	return []string{
		fmt.Sprintf("/tmp/kitty-%d", kittyPID),
		fmt.Sprintf("/private/tmp/kitty-%d", kittyPID),
	}
}

// kittyListenOnFor returns the socket path of the kitty.app at kittyPID, or
// "" if no socket is reachable.
//
// Security: `/tmp` is world-writable, so a malicious local process could
// pre-plant a unix socket at `/tmp/kitty-{PID}` before kitty itself binds.
// We require the socket file's owner UID to match the current user — kitty
// binds with its own credentials, so a foreign-owned socket at that path is
// either stale or hostile; either way, we skip it.
func kittyListenOnFor(kittyPID int) string {
	myUID := uint32(os.Getuid())
	for _, p := range kittySocketCandidates(kittyPID) {
		fi, err := os.Stat(p)
		if err != nil || fi.Mode()&os.ModeSocket == 0 {
			continue
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != myUID {
			continue
		}
		return "unix:" + p
	}
	return ""
}

// kittyWindowIDForPID queries kitty's remote-control socket and returns the
// id of the kitty-window whose foreground_processes include sessionPID, or
// "" when no match is found (or kitten fails). Used to back-fill
// KittyWindowID for sessions whose own env didn't expose KITTY_WINDOW_ID
// (e.g., the pi adapter — pi's env is unreadable via sysctl). Bounded
// 2-second timeout; runs at session-birth so latency is acceptable.
func kittyWindowIDForPID(ctx context.Context, socket string, sessionPID int) (string, bool) {
	return kittyWindowIDForPIDVia(ctx, socket, sessionPID, func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, kittenPath, "@", "--to", socket, "ls")
	})
}

// kittyWindowIDForPIDVia is kittyWindowIDForPID with the shellout injected.
// The second return is #1537's sixth instance of the family: whether kitten
// answered at all.
//
// No answeredExitCodes: any normal exit of `kitten @ ls` is an answer — a
// non-zero one means kitty declined to describe its windows, which is a
// verdict about kitty, where a killed kitten is a verdict about nothing.
//
// The guard below reports PROBED, not a failure, and that split is deliberate.
// An absent kitten binary or an empty socket is a settled property of this
// installation — "there is no window id to be had here" — which is the same
// reading osutil_linux.go and osutil_other.go give their stubs. Calling it a
// failed probe would poison hostIdentity's completeness permanently on any
// machine where kitten is not on the trusted path, in exchange for nothing:
// only an invocation that actually ran and did not answer is new information.
func kittyWindowIDForPIDVia(ctx context.Context, socket string, sessionPID int, build shelloutCmd) (string, bool) {
	if kittenPath == "" || socket == "" || sessionPID <= 0 {
		return "", true
	}
	out, err := runProbe(ctx, probeKittenWindow, build)
	if !probeAnswered(err) {
		return "", false
	}
	return parseKittenLsForPID(out, sessionPID), true
}

// kittyLsWindow is one entry of a `kitten @ ls` response's tabs[].windows[].
type kittyLsWindow struct {
	ID                  int `json:"id"`
	PID                 int `json:"pid"`
	ForegroundProcesses []struct {
		PID int `json:"pid"`
	} `json:"foreground_processes"`
}

// kittyLsTab is one entry of a `kitten @ ls` response's os_windows[].tabs[].
type kittyLsTab struct {
	Windows []kittyLsWindow `json:"windows"`
}

// kittyLsOSWindow is one top-level entry of a `kitten @ ls` JSON response.
type kittyLsOSWindow struct {
	Tabs []kittyLsTab `json:"tabs"`
}

// parseKittenLsForPID parses a `kitten @ ls` JSON response and returns the
// id (as a decimal string) of the kitty-window whose `pid` or
// `foreground_processes[].pid` matches sessionPID, or "" if no match.
// Exposed as a separate function so the JSON-handling can be unit-tested
// without spawning a real kitty.
func parseKittenLsForPID(out []byte, sessionPID int) string {
	var osWindows []kittyLsOSWindow
	if err := json.Unmarshal(out, &osWindows); err != nil {
		return ""
	}
	for _, w := range osWindows {
		for _, t := range w.Tabs {
			if id := findKittyWindowIDForPID(t.Windows, sessionPID); id != "" {
				return id
			}
		}
	}
	return ""
}

// findKittyWindowIDForPID scans one tab's windows for one whose own pid or
// any foreground_processes[].pid matches sessionPID, returning its window id
// (decimal string), or "" if none match.
func findKittyWindowIDForPID(windows []kittyLsWindow, sessionPID int) string {
	for _, kw := range windows {
		if kw.PID == sessionPID {
			return strconv.Itoa(kw.ID)
		}
		for _, fg := range kw.ForegroundProcesses {
			if fg.PID == sessionPID {
				return strconv.Itoa(kw.ID)
			}
		}
	}
	return ""
}

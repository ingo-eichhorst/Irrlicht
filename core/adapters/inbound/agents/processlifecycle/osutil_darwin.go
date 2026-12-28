//go:build darwin

package processlifecycle

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"irrlicht/core/pkg/pathutil"
)

// psPath and plutilPath are resolved once from a fixed set of trusted
// directories rather than trusted PATH, per go:S4036.
var (
	psPath     = pathutil.MustResolve("ps")
	plutilPath = pathutil.MustResolve("plutil")
)

// processTTY returns the controlling TTY of pid in the form "/dev/ttysNNN",
// or "" if the process has no controlling terminal (hardened-runtime
// children often don't), plus whether the ps lookup ANSWERED at all — those
// were one value until #1533, and merging them reported a ps the ceiling
// killed as "this process has no terminal", silently and permanently for that
// identity. The result is normalized
// to match Terminal.app's AppleScript `tty` property format — `ps -o tty=`
// on macOS omits the "/dev/" prefix that AppleScript returns. This is host
// enrichment (window targeting), not observation, so other platforms stub it.
func processTTY(ctx context.Context, pid int) (string, bool) {
	return processTTYVia(ctx, pid, func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, psPath, "-o", "tty=", "-p", strconv.Itoa(pid))
	})
}

// processTTYVia is processTTY with the shellout injected. The second return is
// #1533: whether ps actually answered.
//
// The two empty strings below used to be one. "ps could not be run" and "this
// process has no controlling terminal" are the family's usual pair, and only
// the second is a verdict — a hardened-runtime child genuinely has no tty, and
// reporting one anyway would misroute a click.
//
// No answeredExitCodes: for ps ANY normal exit is an answer. It exits 1 for a
// pid it cannot find (measured), which is a real "no such process", not a
// probe that did not run — so the allowlist form would turn every reaped pid
// into a non-answer and poison hostIdentity's completeness for it.
func processTTYVia(ctx context.Context, pid int, build shelloutCmd) (tty string, probed bool) {
	if pid <= 0 {
		// Nothing was asked, so nothing failed — the same reading bundleIDVia
		// gives an empty appPath.
		return "", true
	}
	out, err := runProbe(ctx, probePSTTY, build)
	if !probeAnswered(err) {
		return "", false
	}
	tty = strings.TrimSpace(string(out))
	if tty == "" || tty == "?" || tty == "??" || tty == "-" {
		return "", true
	}
	if !strings.HasPrefix(tty, "/dev/") {
		tty = "/dev/" + tty
	}
	return tty, true
}

// errEnvHidden reports that KERN_PROCARGS2 answered but carried zero env
// entries of ANY kind (not merely none of the caller's keys) — the signature
// of a hardened-runtime process (e.g. Anthropic's signed `claude` binary),
// where the kernel strips env from the response entirely. Without this
// signal that case is indistinguishable from a normal process that simply
// has none of the caller's keys set, which is exactly the "absent" vs.
// "unreadable" collapse #2002 §1's fixture table forbids — and it is the
// process this matters most for, since claude is the primary target this
// package observes. ReadLauncherEnv discards the error either way (its
// ancestry fallback already exists for this exact case), so callers other
// than the endpoint-route reader are unaffected by this becoming an error
// rather than an empty map.
var errEnvHidden = fmt.Errorf("kern.procargs2 answered with zero env entries — env is hidden, not merely lacking the requested keys")

// readProcessEnv reads the exec-time env of pid via KERN_PROCARGS2 sysctl
// and returns the entries whose key is in keys — selective RETENTION, not
// selective reading by the kernel: the sysctl call always returns the whole
// procargs2 buffer, and the filtering happens here. Modern macOS disables env
// visibility in `ps e`, so this is the only non-cgo, non-TCC path.
//
// A nil or empty keys returns an empty map (nothing to retain, but the read
// still ran) rather than errEnvHidden — that distinction needs at least one
// requested key to be meaningful.
func readProcessEnv(pid int, keys map[string]struct{}) (map[string]string, error) {
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, fmt.Errorf("sysctl kern.procargs2 pid %d: %w", pid, err)
	}
	out, scanned := parseProcargs2(buf, keys)
	return envHiddenOrAbsent(out, scanned, keys)
}

// envHiddenOrAbsent applies the errEnvHidden sentinel to parseProcargs2's
// result. Split out of readProcessEnv so the hidden-vs-absent decision is
// testable against a synthetic buffer's (out, scanned) pair, with no real
// sysctl call (and therefore no dependency on a live hardened-runtime
// process being available to test against).
func envHiddenOrAbsent(out map[string]string, scanned int, keys map[string]struct{}) (map[string]string, error) {
	if scanned == 0 && len(keys) > 0 {
		return nil, errEnvHidden
	}
	return out, nil
}

// readProcInfo returns the parent PID and executable path of pid using a
// bounded `ps` shell-out. Same 2-second timeout pattern as the sibling
// helpers. We shell out rather than parse `kinfo_proc` from sysctl because
// ps already handles the comm-vs-argv-path distinction we need, and the
// existing package is built around these bounded exec calls.
//
// The error says WHICH of three things happened, and since #1574 the first two
// are not the same fact:
//
//   - probeAnswered false — `ps` was killed by its ceiling, never started, or
//     failed to fork. Nothing was learned about pid. This is the branch #1492,
//     #1513 and #1524 are all about, and the one whose downstream cost is an
//     ancestry walk that cannot be completed.
//   - errProcessGone — `ps` RAN and reported no such process. macOS `ps -p`
//     exits 1 with empty output for a pid it cannot find (measured), which is
//     the same fact processTTYVia's doc has always named as an ANSWER. It is
//     wrapped rather than returned bare so the pid stays in the message.
//   - anything else — `ps` answered with a line this daemon could not parse.
//     Rare enough that no counter separates it, and it is stated here because
//     it is the one remaining way an ANSWERED probe still ends a walk as if it
//     had not answered.
//
// Both of the first two still end the walk: a process that is gone has no
// ancestry left to read, so there is no verdict about its host either way. The
// difference is reported, not acted on — errProcessGone's doc carries why
// terminating as if at PID 1 was rejected.
func readProcInfo(ctx context.Context, pid int) (ppid int, cmd string, err error) {
	out, err := runProbe(ctx, probePSProcInfo, func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, psPath, "-o", "ppid=,comm=", "-p", strconv.Itoa(pid))
	})
	if !probeAnswered(err) {
		return 0, "", fmt.Errorf("ps pid %d: %w", pid, err)
	}
	// Reached with err non-nil for the ordinary "no such process" exit 1, whose
	// stdout is empty — the same empty output an (unobserved) exit 0 would
	// produce for a pid that vanished between the fork and the read, so both
	// arrive here as one fact rather than as two spellings of it.
	line := strings.TrimSpace(string(out))
	if line == "" {
		return 0, "", fmt.Errorf("ps pid %d: %w", pid, errProcessGone)
	}
	// ppid is the first whitespace-separated token; everything after is the
	// command path (which may itself contain spaces, e.g. "Visual Studio Code").
	space := strings.IndexAny(line, " \t")
	if space < 0 {
		return 0, "", fmt.Errorf("unexpected ps output for pid %d: %q", pid, line)
	}
	ppid, err = strconv.Atoi(strings.TrimSpace(line[:space]))
	if err != nil {
		return 0, "", fmt.Errorf("parse ppid %q: %w", line[:space], err)
	}
	cmd = strings.TrimSpace(line[space:])
	return ppid, cmd, nil
}

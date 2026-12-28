//go:build darwin

package processlifecycle

import "context"

// maxAncestry caps how far up the parent-process chain we walk when
// env capture failed. Four is the typical depth for a Claude Code session
// inside VS Code's integrated terminal (claude → zsh → Code Helper → Code);
// ten gives generous headroom for tmux / SSH nesting.
const maxAncestry = 10

// resolveHostFromAncestry walks the parent-process chain of pid and returns
// both the first recognized host app's TERM_PROGRAM string and the PID at
// which it was found. Returns ("", 0) when no supported host appears within
// maxAncestry levels.
//
// complete reports whether the walk reached that verdict on its own terms —
// it found a host, ran out of chain, or ran out of depth — rather than
// aborting because a `ps` did not produce a readable ancestor. Those two produce
// the same ("", 0) and are different facts: the first is evidence that this
// process has no local window, the second is no evidence at all. Every abort is
// a readProcInfo failure, which is either that helper's 2s ceiling on a loaded
// machine (#1492) — or, since #1529, ctx's aggregate budget expiring first,
// which produces the same non-answer for the same reason — or, since #1574, a
// `ps` that ANSWERED "no such process" for a pid that has been reaped. The two
// are the same abort here, deliberately: with no ancestry left to read there is
// no verdict about the host either way, so the bit this function returns is the
// same and only the REASON differs. The caller that acts on the distinction
// between an abort and a completed walk is resolveClientHostIdentity; the caller
// that acts on the reason behind the abort is the #784 gate, which reads it off
// the shared read memo (walkEndOf).
//
// Intentionally ignores tmux: tmux's env vars (TMUX, TMUX_PANE) come from
// the regular env-capture path when readable, and a tmux-only ancestor
// (without a known host terminal above it) can't be brought to the front
// by NSWorkspace.
// reads is the per-resolve dedup of the `ps` reads this walk shares with
// resolveHostBundleIDFromAncestry (#1544). It is never nil on this platform —
// every caller builds one with newAncestryReads — and the walk goes through it
// rather than calling readProcInfo directly, because a walk that reaches its
// own read is a walk walk 2 cannot share.
func resolveHostFromAncestry(ctx context.Context, pid int, reads *ancestryReads) (termProgram string, hostPID int, complete bool) {
	return resolveHostFromAncestryVia(ctx, pid, reads.probe)
}

// resolveHostFromAncestryVia is resolveHostFromAncestry with the per-PID read
// injected — the same idiom resolveHostBundleIDVia has had since #1524, and
// needed here for the same reason: no arrangement of live processes can drive a
// read into a chosen failure, or be counted, on purpose.
func resolveHostFromAncestryVia(ctx context.Context, pid int, procInfo procInfoProbe) (termProgram string, hostPID int, complete bool) {
	return nearestNamedAncestor(ctx, pid, procInfo, termProgramForAppPath)
}

// nearestNamedAncestor walks the parent-process chain of pid, itself included,
// to the first process whose command nameOf has a name for. complete is
// resolveHostFromAncestry's.
func nearestNamedAncestor(ctx context.Context, pid int, procInfo procInfoProbe, nameOf func(cmd string) string) (name string, foundPID int, complete bool) {
	cur := pid
	for i := 0; i < maxAncestry && cur > 1; i++ {
		ppid, cmd, err := procInfo(ctx, cur)
		if err != nil {
			return "", 0, false
		}
		if name := nameOf(cmd); name != "" {
			return name, cur, true
		}
		if ppid == cur || ppid <= 1 {
			return "", 0, true
		}
		cur = ppid
	}
	return "", 0, true
}

// newAncestryReads is the production binding of the per-resolve read memo:
// darwin is the one platform whose ancestry walks actually shell out.
func newAncestryReads() *ancestryReads { return newAncestryReadsVia(readProcInfo) }

// resolveTermProgramFromAncestry is a thin wrapper that discards the host
// PID. Kept for the existing call site that only cares whether kitty (or any
// other host) appears in the chain; callers that also need the host PID
// should use resolveHostFromAncestry directly to avoid a second walk.
func resolveTermProgramFromAncestry(ctx context.Context, pid int) string {
	term, _, _ := resolveHostFromAncestry(ctx, pid, newAncestryReads())
	return term
}

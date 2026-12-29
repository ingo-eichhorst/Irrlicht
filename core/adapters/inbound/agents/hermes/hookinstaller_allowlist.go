package hermes

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"irrlicht/core/pkg/atomicfile"
	"irrlicht/core/pkg/hookbeacon"
)

// --- hermes' shell-hook allowlist ---

// allowlistFile mirrors the JSON hermes reads and writes
// (agent/shell_hooks.load_allowlist / save_allowlist). Unknown top-level keys
// are preserved through a round trip so a future hermes field is not dropped
// by irrlicht recording an approval.
type allowlistFile struct {
	Approvals []allowlistEntry `json:"approvals"`
	Extra     map[string]json.RawMessage
}

// allowlistEntry is one (event, command) approval.
type allowlistEntry struct {
	Event                 string `json:"event"`
	Command               string `json:"command"`
	ApprovedAt            string `json:"approved_at"`
	ScriptMtimeAtApproval string `json:"script_mtime_at_approval,omitempty"`
}

func (f *allowlistFile) UnmarshalJSON(b []byte) error {
	raw := map[string]json.RawMessage{}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if a, ok := raw["approvals"]; ok {
		// hermes itself tolerates a non-list `approvals` by replacing it, so a
		// decode failure here is normalized the same way rather than blocking
		// the install on a file the agent would silently repair.
		if err := json.Unmarshal(a, &f.Approvals); err != nil {
			f.Approvals = nil
		}
		delete(raw, "approvals")
	}
	f.Extra = raw
	return nil
}

func (f allowlistFile) MarshalJSON() ([]byte, error) {
	out := map[string]json.RawMessage{}
	for k, v := range f.Extra {
		out[k] = v
	}
	approvals := f.Approvals
	if approvals == nil {
		approvals = []allowlistEntry{}
	}
	b, err := json.Marshal(approvals)
	if err != nil {
		return nil, err
	}
	out["approvals"] = b
	return json.Marshal(out)
}

func readAllowlist() (allowlistFile, error) {
	path, err := AllowlistPath()
	if err != nil {
		return allowlistFile{}, err
	}
	src, err := os.ReadFile(path) // #nosec G304 -- path resolved from the adapter's own Hermes home
	if errors.Is(err, os.ErrNotExist) {
		return allowlistFile{}, nil
	}
	if err != nil {
		return allowlistFile{}, err
	}
	var f allowlistFile
	if err := json.Unmarshal(src, &f); err != nil {
		// hermes' own loader returns an empty skeleton for unparseable JSON
		// and then overwrites it. Matching that is the only way an install can
		// succeed against a file the agent already treats as absent — the
		// alternative is a permanent refusal over a file nothing will repair.
		return allowlistFile{}, nil
	}
	return f, nil
}

func writeAllowlist(f allowlistFile) error {
	path, err := AllowlistPath()
	if err != nil {
		return err
	}
	// indent 2 + sorted keys is exactly what hermes' own save_allowlist emits
	// (json.dumps(data, indent=2, sort_keys=True)), so a subsequent write by
	// hermes produces no diff against ours. encoding/json sorts map keys, and
	// the struct's own field order matches hermes' alphabetical output.
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, append(b, '\n'))
}

// isOurApproval reports whether an allowlist entry is one irrlicht wrote. It
// matches the beacon SENTINEL rather than the exact command, deliberately: an
// approval naming an irrlichd that has since moved is still ours, and
// recognizing it is the precondition for replacing it instead of leaving a
// dead approval beside the live one.
func isOurApproval(e allowlistEntry) bool {
	return strings.Contains(e.Command, hookbeacon.Sentinel(AdapterName))
}

// ensureAllowlisted records one approval per installed event for command,
// replacing any previous irrlicht approval. Reports whether anything changed.
func ensureAllowlisted(command string) (bool, error) {
	f, err := readAllowlist()
	if err != nil {
		return false, err
	}
	want := desiredApprovals(command, existingApprovedAt(f, command))

	kept := make([]allowlistEntry, 0, len(f.Approvals))
	for _, e := range f.Approvals {
		if !isOurApproval(e) {
			kept = append(kept, e)
		}
	}
	next := append(kept, want...)
	if approvalsEqual(f.Approvals, next) {
		return false, nil
	}
	f.Approvals = next
	return true, writeAllowlist(f)
}

// existingApprovedAt returns the timestamp already recorded for command, so a
// re-run that changes nothing else does not churn the file — and so the user's
// original approval time survives an irrlicht upgrade. Empty when there is no
// current approval for this exact command.
func existingApprovedAt(f allowlistFile, command string) string {
	for _, e := range f.Approvals {
		if e.Command == command && e.ApprovedAt != "" {
			return e.ApprovedAt
		}
	}
	return ""
}

func desiredApprovals(command, approvedAt string) []allowlistEntry {
	if approvedAt == "" {
		approvedAt = time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
	}
	mtime := scriptMtimeISO()
	out := make([]allowlistEntry, 0, len(installedHookEvents))
	for _, e := range installedHookEvents {
		out = append(out, allowlistEntry{
			Event:                 e,
			Command:               command,
			ApprovedAt:            approvedAt,
			ScriptMtimeAtApproval: mtime,
		})
	}
	return out
}

// scriptMtimeISO renders the modification time of the interpreter the command
// names, the way hermes' own _record_approval does.
//
// hermes derives the "script" from the first path-shaped token of the command,
// which for the wrapped form is the interpreter — a file that does not change
// when irrlicht is upgraded. An unreadable one yields "", which hermes' own
// helper also returns and which its drift check treats as "no baseline".
func scriptMtimeISO() string {
	info, err := os.Stat(shellInterpreter)
	if err != nil {
		return ""
	}
	return formatScriptMtimeISO(info.ModTime())
}

// formatScriptMtimeISO renders t the way hermes' own script_mtime_iso
// (agent/shell_hooks.py) renders a Python datetime: via
// datetime.isoformat().replace("+00:00", "Z"), which OMITS the
// fractional-seconds component entirely when microseconds are exactly zero
// and otherwise always emits exactly 6 digits — never any other precision.
//
// This is not a cosmetic choice: `hermes hooks doctor` (hermes_cli/hooks.py)
// compares its own freshly-recomputed mtime against the ScriptMtimeAtApproval
// this function writes with a LEXICOGRAPHIC `mtime_now > mtime_at` on these
// strings, not a parsed-time comparison. A format that always appends
// ".000000Z" disagrees with hermes' own zero-microsecond spelling even when
// the two instants are identical: "...17Z" sorts AFTER "...17.000000Z"
// because 'Z' (0x5A) is greater than '.' (0x2E) in a byte-wise compare — a
// permanent false "script modified since approval" on every doctor run
// against a file (like /bin/sh) whose mtime carries no fractional component.
//
// Verified live (issue #1766): this machine's `/bin/sh` has a
// zero-nanosecond mtime, and before this fix `hermes hooks doctor` reported
// all three installed hooks as drifted despite nothing having changed —
// `was 2026-04-30T19:33:17.000000Z, now 2026-04-30T19:33:17Z` for an
// UNCHANGED mtime, the ".000000Z" half written by the pre-fix version of
// this function and the "Z"-only half computed live by hermes itself.
//
// This closes the digit-COUNT gap (0 vs 6), which is what the live evidence
// above actually exercises and the only thing #1766 found broken. It does
// NOT chase digit-VALUE agreement for a nonzero fraction: hermes derives its
// microseconds from Python's `round()` on a float-seconds mtime (round half
// to even), while this truncates the integer nanosecond value — a
// pre-existing gap, unchanged by this fix, that could in principle still
// misalign a sub-microsecond-boundary mtime. Not fixed here because nothing
// live observed it; flagged so a future report of drift on a NONZERO
// fraction is not mistaken for a regression of this fix.
func formatScriptMtimeISO(t time.Time) string {
	t = t.UTC()
	if t.Nanosecond() == 0 {
		return t.Format("2006-01-02T15:04:05Z")
	}
	return t.Format("2006-01-02T15:04:05.000000Z")
}

func approvalsEqual(a, b []allowlistEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// unallowlistedEvents returns the installed events that command is not
// approved for, in installedHookEvents order.
func unallowlistedEvents(command string) ([]string, error) {
	f, err := readAllowlist()
	if err != nil {
		return nil, err
	}
	approved := map[string]bool{}
	for _, e := range f.Approvals {
		if e.Command == command {
			approved[e.Event] = true
		}
	}
	var missing []string
	for _, e := range installedHookEvents {
		if !approved[e] {
			missing = append(missing, e)
		}
	}
	return missing, nil
}

// removeAllowlisted drops every irrlicht approval. Reports whether anything
// changed. A file that does not exist is not created.
func removeAllowlisted() (bool, error) {
	path, err := AllowlistPath()
	if err != nil {
		return false, err
	}
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		return false, nil
	}
	f, err := readAllowlist()
	if err != nil {
		return false, err
	}
	kept := make([]allowlistEntry, 0, len(f.Approvals))
	for _, e := range f.Approvals {
		if !isOurApproval(e) {
			kept = append(kept, e)
		}
	}
	if len(kept) == len(f.Approvals) {
		return false, nil
	}
	f.Approvals = kept
	return true, writeAllowlist(f)
}

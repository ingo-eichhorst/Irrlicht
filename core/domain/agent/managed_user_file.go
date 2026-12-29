package agent

import "strings"

// ManagedUserFile is the outside-the-adapter half of a permission that writes a
// shared user-owned file (#1357, widened by #1383).
//
// Two places have to enumerate those files. The daemon's `--uninstall-hooks`
// must leave nothing behind pointing at a dead port. And the onboarding
// recorder backs them up before running a grant-all daemon against the user's
// real $HOME — grant-all exercises EVERY modify permission's Apply closure, so
// the recorder's protected set is "every managed user file", not "every hook
// config": it is what stops a recording leaving irrlicht's managed blocks in
// the user's own ~/.claude/CLAUDE.md and ~/.config/kitty/kitty.conf.
//
// Both lists used to be hand-maintained literals, correct only for as long as
// the adapter set stayed frozen. Declaring the file here — next to the
// Apply/Remove closures that write it — makes both a projection of the consent
// catalog, so a new adapter is covered by existing over being remembered.
//
// The two consumers read DIFFERENT slices of the same declaration and that is
// deliberate: the recorder protects everything, while `--uninstall-hooks`
// narrows to HooksPermissionKey so it never revokes a capability the user did
// not ask it to touch.
type ManagedUserFile struct {
	// Path resolves the ABSOLUTE path of the file this permission writes,
	// honoring the same env overrides the adapter's own installer honors
	// (e.g. CODEX_HOME, XDG_CONFIG_HOME). It must resolve the real path
	// rather than a display string: the recorder backs up and restores
	// exactly what it returns.
	Path func() (string, error)
	// Uninstall removes irrlicht's content from that file, reporting whether
	// it modified anything. Required, not optional: a permission that can
	// write a user-owned file it cannot take itself back out of is the state
	// this declaration exists to make impossible.
	Uninstall func() (bool, error)

	// Verify reports what our entries look like in that file RIGHT NOW,
	// without writing anything (issue #1372).
	//
	// It exists because the install is not a one-shot fact. An agent whose own
	// UI rewrites its settings can delete our entries between the grant and
	// the next hook: gemini-cli's writer is sync-by-omission — it drops every
	// key absent from the snapshot the CLI took at startup, recursively — and
	// one of its write paths (saveModelChange) is not even user-initiated. The
	// symptom is indistinguishable from every other silent hook failure: a
	// permission still reading `granted`, no error anywhere, and waiting
	// detection quietly degraded.
	//
	// Read-only is the contract, not an implementation detail. The repair is a
	// separate step run through the permission service, so that the write
	// stays behind the same consent gate the original install passed, and so
	// that a verifier can never become a way to write to a config the user
	// withdrew consent for (#570).
	Verify func() (HookEntryStatus, error)

	// Version declares the upstream CLI version floor this install requires
	// (issue #1365). Nil means the permission declares no floor and installs
	// unconditionally — which is what Claude Code's hooks did for their whole
	// life, and what a new hook adapter would inherit by default, so a nil on a
	// HooksPermissionKey permission is a decision worth stating rather than an
	// omission (TestEveryHookInstallDeclaresAVersionFloor enforces it there).
	// Permissions that patch a config file irrlicht owns end-to-end — the
	// CLAUDE.md instruction blocks, the kitty remote-control block — depend on
	// no upstream CLI feature and leave it nil.
	//
	// With Variants declared, Version is the ENVELOPE: Min is the lowest
	// variant's floor, Max the highest variant's ceiling, and Probe, Observed
	// and ObservedRequires say how the installed version is learnt, once for
	// every variant.
	Version *VersionGate

	// Variants declares one artifact per upstream major for a hook install
	// whose upstream changed its extension format between majors (#2108):
	// opencode 2.x refuses the 1.x plugin file on every load (measured, #2104
	// item 10), and 1.x's loader rejects an export that is neither a function
	// nor an object carrying server() (read out of the 1.14.50 bundle — see
	// opencode's TestShippedPluginExportsOnlyAFunction), which the 2.x shape
	// is, so a single file can no longer serve both. Each variant
	// has its own version range, its own event list, and the closures that
	// install and verify it; every variant writes the same Path, so an upgrade
	// is a rewrite in place and Uninstall stays one rule.
	//
	// Empty is the single-artifact shape every other adapter declares, and
	// nothing about it changes: Apply, Verify and Version describe the one
	// install. Non-empty, PermissionService resolves the installed version
	// once, selects the variant whose range holds it (SelectVariant), and runs
	// THAT variant's Apply; the #1372 re-verification checks THAT variant's
	// Verify. The permission's own Apply and Writes.Verify are still declared
	// — the registry tripwires require them, and the managed-writes grader and
	// the per-adapter gating contract run them directly — but PermissionService
	// runs neither for a variant declaration (runClosureEffect,
	// HookEntryVerifier.verifyTarget).
	Variants []HookVariant

	// Also resolves zero or more ADDITIONAL shared, user-owned files this
	// permission's single Apply closure writes, beyond Path (issue #1718).
	//
	// Path stays what every existing narrowed projection (agents.HookConfigs,
	// `--uninstall-hooks`) means by "the file this permission writes" — adding
	// this field changes that meaning for nobody, and all eight declaration
	// sites that existed before it compile and behave unchanged with it left
	// nil. It exists because mistral-vibe's hooks install is the first whose
	// Apply genuinely spans two files: the hook entries themselves
	// ($VIBE_HOME/hooks.toml) and a separate boolean gate
	// (enable_experimental_hooks in $VIBE_HOME/config.toml) that Vibe
	// 2.19.1–2.20.x require true or the entries are never read; from 2.21.0
	// the install deletes that line instead (#2171), still a write to the
	// second file. Neither #1449's grant-all refusal nor
	// the recorder's full backup/restore sweep (agents.ManagedUserFiles) can see
	// a write this field does not name — an undeclared secondary write is
	// invisible to both, which is the exact shape of the incident #1449 exists
	// to prevent, so both MUST resolve every entry here with the same rigor as
	// Path (core/application/services/permission_shared_config_gate.go,
	// core/adapters/inbound/agents/managedfiles.go).
	//
	// Deliberately not folded into Path becoming a slice: Path is read by name
	// in enough places (log lines, the narrowed uninstall commands' per-file
	// reporting) that widening its type would touch every one of them for a
	// property only two adapters need. An adapter with a second file appends
	// one resolver here instead.
	Also []func() (string, error)

	// RealFixture declares this permission's committed, real-world config
	// document (issue #1756) — a document CAPTURED from the agent's own
	// output (or the shared file it manages), not one any test constructed.
	//
	// #1753 shipped because every hook-install test in the tree graded
	// against a config its OWN test wrote: a document whose shape the test
	// author already knew how to handle. mistral-vibe's real config.toml
	// (core/adapters/inbound/agents/vibe/testdata/real-config-2.19.1.toml,
	// captured for #1755) carries twelve multi-line arrays no hand-written
	// fixture ever had; hooktoml's splicer refused all of them, Apply failed,
	// and consent kept reading granted. Nil means no such document is
	// declared — which TestEveryHookInstallDeclaresARealConfigFixture
	// (core/adapters/inbound/agents/hookrealfixture_test.go) flags for any
	// hooks-installing adapter not named in that test's own explicit,
	// reasoned gap list, so an omission is a loud failure rather than a
	// silent one.
	RealFixture *RealConfigFixture
}

// RealConfigFixture is one committed, real-world config fixture (issue
// #1756): a maintainer-captured copy of a document the AGENT ITSELF
// produced (or manages, for a shared settings file), secrets redacted,
// exercised by the declaring adapter's own install/uninstall tests in
// addition to whatever synthetic documents those tests construct by hand.
type RealConfigFixture struct {
	// Path is the fixture file, relative to the declaring adapter's own
	// package directory — e.g. "testdata/real-config-2.19.1.toml". Read by
	// TestEveryHookInstallDeclaresARealConfigFixture to confirm the file
	// actually exists and is not a stub, and referenced (as a literal) by
	// the adapter's own guard test that reads it.
	Path string

	// CLIVersion is the upstream CLI version that produced the captured
	// document, so a later reader can tell how stale the evidence is — the
	// same staleness problem docs/replay-testing.md names for replay
	// goldens. Required whenever Path is set: an unstamped fixture is
	// evidence nobody can date.
	CLIVersion string
}

// HookEntryStatus is one read-only look at an install (issue #1372): which of
// the events the adapter installs are no longer represented in the config file
// the way we would write them today.
//
// The two buckets are kept apart because they are different accidents, even
// though the repair for both is the same call. Missing means nothing carrying
// our sentinel is in that event's array at all — somebody deleted it, which is
// the gemini-cli sync-by-omission case. Stale means an entry of ours IS there
// but no longer canonical — most often pointing at a port this daemon is not
// listening on (#1178), which a user reading the file would not spot as broken.
type HookEntryStatus struct {
	// Missing are event names with no irrlicht entry left in the file.
	Missing []string
	// Stale are event names whose irrlicht entry is present but not in the
	// shape (or at the endpoint) we would install today.
	Stale []string
}

// Intact reports whether the install needs nothing done to it.
func (s HookEntryStatus) Intact() bool {
	return len(s.Missing) == 0 && len(s.Stale) == 0
}

// Damage renders the finding for a log line, e.g. "missing: Stop, Notification;
// stale: PreToolUse". Empty for an intact install, so a caller never logs a
// verdict with nothing behind it.
func (s HookEntryStatus) Damage() string {
	var parts []string
	if len(s.Missing) > 0 {
		parts = append(parts, "missing: "+strings.Join(s.Missing, ", "))
	}
	if len(s.Stale) > 0 {
		parts = append(parts, "stale: "+strings.Join(s.Stale, ", "))
	}
	return strings.Join(parts, "; ")
}

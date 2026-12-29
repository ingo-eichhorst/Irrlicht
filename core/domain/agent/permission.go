package agent

import "irrlicht/core/domain/permission"

// Permission declares one consent-gated capability of an adapter: what
// it touches, what feature it unlocks, and (for modify-kind entries) how
// to apply and undo the modification. The daemon exercises nothing — no
// install, no read — until the user grants the permission (issue #570).
// At most ONE observe-kind permission per adapter is meaningful: the gate that
// enforces observe consent resolves an adapter to its first observe-kind
// permission, so a second would never be consulted. An adapter that reads an
// additional file names it in the existing observe permission's Touches/Detail
// (the user-visible contract) rather than declaring another one.
type Permission struct {
	Key             string          // stable identifier, e.g. "hooks", "transcripts"
	Kind            permission.Kind // modify (writes a file) or observe (reads only)
	Title           string          // short label for the wizard row
	FeatureUnlocked string          // what granting enables
	Touches         string          // what the daemon reads/writes when granted
	Detail          string          // expanded (i) text: exact paths/commands, how to undo

	// Apply performs the modification on grant; Remove undoes it on
	// revoke. Nil for observe-kind permissions — their effect (starting
	// and stopping the agent's watchers) is owned by the daemon wiring.
	Apply  func() error
	Remove func() error

	// RequiresExplicitGrant keeps this permission out of
	// IRRLICHT_PERMISSION_MODE=grant-all's auto-grant: PermissionService.Start
	// leaves it in whatever state the store holds (pending on a fresh home),
	// so only a person answering it grants it. For a permission whose grant
	// is itself an assertion only the user can make (issue #2012: "the
	// Mistral account in this Chrome profile is the one your vibe CLI uses"),
	// or whose effect reads data a recording or dev daemon on the real $HOME
	// must never touch unasked (a browser's cookies and its Keychain key).
	// TestGrantAll_LeavesAnExplicitGrantPermissionUnanswered pins the
	// service's half, and TestConsentCatalog_ExplicitGrantPermissionsSurviveGrantAll
	// (core/cmd/irrlichd) every declaration that sets it.
	RequiresExplicitGrant bool

	// Writes is non-nil for every permission whose Apply closure writes a
	// shared, user-owned file — a file that follows $HOME rather than
	// IRRLICHT_HOME, and that therefore outlives the daemon that wrote it. It
	// carries what callers OUTSIDE the adapter need: which file, and how to
	// take irrlicht's content back out.
	Writes *ManagedUserFile

	// Advisory declares paths this permission's Apply is KNOWN to cause to be
	// written, that ManagedUserFile cannot represent (issue #1748). The
	// motivating case: kiro-cli/hooks's Apply shells out to the real
	// `kiro-cli` binary, and that child process writes its OWN identity store
	// ($HOME/Library/Application Support/kiro-cli/data.sqlite3) as a side
	// effect of merely launching — measured true even when the install itself
	// fails. Also cannot hold this because Also's whole contract (#1718)
	// assumes what ManagedUserFile assumes everywhere else: the content is
	// irrlicht's, so Uninstall can remove it and a snapshot/restore can safely
	// stand in for "don't touch it". Neither holds for an agent CLI's own
	// database:
	//
	//   - It carries no irrlicht content, so Uninstall is meaningless for it.
	//   - Where it lives is platform-specific and has only been verified on
	//     one OS (kiro-cli's own resolver may put it somewhere else entirely
	//     on another).
	//   - It is a live external store; blindly snapshotting and restoring one
	//     is a corruption risk, not a protection.
	//
	// So Advisory entries are declared for VISIBILITY only:
	// --print-advisory-files reports them separately from
	// --print-managed-files, and the recording rig warns that a recording
	// touched them without attempting to back them up or restore them. See
	// agents.AdvisoryFiles and core/cmd/irrlichd/managedwrites_test.go's
	// static arm, which now recognizes an Advisory resolver as declared the
	// same way it already recognizes Writes.Path/Also.
	Advisory []AdvisoryWrite
}

// AdvisoryWrite is one path a permission's Apply is known to write that holds
// no irrlicht-authored content — see Permission.Advisory for why it is a
// separate category from ManagedUserFile rather than another Also entry.
type AdvisoryWrite struct {
	// Path resolves the absolute path the write is known to land at. Unlike
	// ManagedUserFile.Path, a resolution error here is tolerated by every
	// consumer (agents.AdvisoryFiles skips it) rather than treated as fatal:
	// an advisory declaration is explicitly allowed to be scoped to a
	// platform where the write has actually been observed, and "unverified
	// elsewhere" is not the same defect as "our own required config failed to
	// resolve".
	Path func() (string, error)
	// Reason documents what the path is and why it is advisory rather than a
	// Writes.Also entry — shown verbatim by --print-advisory-files and the
	// recording rig's warning.
	Reason string
}

// HooksPermissionKey is the permission key under which an adapter installs
// irrlicht's hooks into an agent-owned config file. It is declared here rather
// than restated per adapter because two things narrow on it from outside the
// adapters: `irrlichd --uninstall-hooks`, which must touch the hook entries and
// nothing else, and the registry-wide version-floor tripwire. A per-adapter
// spelling is a string two packages have to agree on by convention (#1383).
const HooksPermissionKey = "hooks"

// InstructionsPermissionKey is the permission key under which an adapter writes
// irrlicht's managed instruction blocks into an agent's user-level instruction
// file (~/.claude/CLAUDE.md today). Declared here for the same reason
// HooksPermissionKey is: `irrlichd --uninstall-task-eta` narrows the
// managed-file projection to it from OUTSIDE the adapter, so a per-adapter
// spelling would be a string two packages agree on by convention.
//
// The narrowing is what keeps that command's name true in both directions — it
// must not revoke the hook entries, and --uninstall-hooks must not revoke this
// (#1437, the sibling of #1425).
const InstructionsPermissionKey = "instructions"

// AccountAPIPermissionKey is the shared permission key a provider's
// account-quota permission declares (issue #2003), covering the credential
// read AND the outbound account-API call TOGETHER as one consent row — the
// high-level design settled in #2003's triage comment answers the question
// this file's own doc comment above raises (only the first observe-kind
// permission per adapter is consulted by ObserveGranted): a provider's
// account-quota permission is declared on its OWN pseudo-adapter Agent value
// (Identity.Name distinct from the provider's real coding-agent adapter,
// e.g. "muse-account-api"), appended to the consent catalog the same way
// core/adapters/inbound/orchestrators/gastown/permission.go and
// core/adapters/inbound/agents/processlifecycle/kitty_permission.go are —
// never as a second Permission entry on the provider's own agent.Agent,
// where it would silently never be consulted.
//
// It is Kind: permission.KindObserve (a credential read plus a network call
// is monitoring, not a filesystem modification) with NON-NIL Apply/Remove —
// the same shape gastown's PermissionKeyState uses for an observe-kind
// permission that still needs an explicit start/stop effect. Apply registers
// the provider with the daemon-wide poller
// (core/application/services.AccountPoller); Remove calls
// AccountPoller.Revoke(providerName), which cancels every in-flight fetch
// for that provider and wipes its cached observations (issue #2003 §1.1:
// revocation must stop in-flight work and prevent a later publication of a
// result that work already produced).
//
// #2003 adds no real provider, so this key is declared but not yet
// appended to any consent catalog entry — #2007 (Muse, the epic's own work
// package B) is the first adapter to construct a Permission with this key and
// wire it into core/cmd/irrlichd/consentcatalog.go, following the gastown
// shape: Kind: permission.KindObserve, a non-nil Apply/Remove pair, and (per
// docs/testing-contracts.md's managed-user-files bullet) a name in
// core/cmd/irrlichd/managedfiles_test.go's applyWritesNoUserFile list,
// because Apply here starts a poller registration rather than writing any
// user-owned file. Confirmed by reading that file directly (not assumed —
// and corrected by review, #2003, which caught this comment first citing
// the similarly-named managedwrites_test.go instead): "gastown/state" is
// already there with the reason "Apply starts and stops the Gas Town
// watcher; it reads ~/gt and writes nothing" — the identical shape an
// account-API Apply needs stated for itself.
const AccountAPIPermissionKey = "account-api"

package agent

import (
	"fmt"

	"irrlicht/core/pkg/cliversion"
)

// VersionGate is a declared minimum upstream-CLI version for a hook install
// (issue #1365).
//
// It is data, not behaviour, and that is the whole point. Codex used to carry
// a private codexSupportsHooks/parseCodexVersion pair and its own
// minHookMajor/Minor/Patch constants; Claude Code carried nothing and wrote
// seven hook entries into ~/.claude/settings.json whatever version was
// installed. A third adapter joins the scheme by declaring two literals here —
// a version string and the argv that prints one — and PermissionService
// enforces it for every adapter identically.
type VersionGate struct {
	// Min is the lowest upstream CLI version at which EVERY event this
	// permission installs is known to the CLI. It is a whole-install floor,
	// not a per-event one: the event set never varies WITHIN an artifact. A
	// permission whose artifact differs by major declares one HookVariant per
	// artifact (#2108), each with its own floor and event list, and this gate
	// is then their envelope.
	Min string

	// Max is an EXCLUSIVE ceiling: the first upstream CLI version this
	// install is known NOT to work at (issue #2105). Empty means no ceiling.
	// It exists for a new upstream major
	// that rejects the artifact this install writes — opencode 2.x refuses the
	// 1.x plugin file on every load — so "the CLI is new enough" stops being
	// the only question. Like Min, it gates the whole install, never single
	// events.
	Max string

	// Probe is the argv that asks the installed CLI its version, e.g.
	// {"claude", "--version"}. Used when Observed is nil or yields nothing.
	// Must be a compile-time literal — it is executed.
	Probe []string

	// Observed, when non-nil, supplies the installed version WITHOUT running
	// anything. Codex sets it: the adapter already captures cli_version from
	// every session header, so the newest transcript answers the question for
	// free and works even when the binary is not on the daemon's PATH. It is
	// consulted first; an empty return falls through to Probe. An adapter with
	// no such signal leaves it nil and gets the probe.
	Observed func() string

	// ObservedRequires, when set, names a permission key of the same adapter
	// that must be granted before Observed is consulted (#2108). An Observed
	// that reads something only that permission discloses — opencode's reads
	// the session database, which only its `database` permission covers —
	// declares it here, and PermissionService skips Observed while that key is
	// not granted, falling through to Probe as if Observed were nil. Empty
	// means Observed reads nothing beyond what the gated permission itself
	// discloses, which is every adapter that declared one before this field.
	ObservedRequires string
}

// VersionBound names which side of a VersionGate refused an install.
type VersionBound int

const (
	// WithinBounds: the install may proceed — the version clears every
	// declared bound, or could not be read (unknown fails open).
	WithinBounds VersionBound = iota
	// BelowFloor: the installed CLI is older than Min.
	BelowFloor
	// AtOrAboveCeiling: the installed CLI is at or above Max — or, for a
	// variant declaration, at or above one variant's ceiling and below the
	// next one's floor (SelectVariant).
	AtOrAboveCeiling
	// VersionUnknown: a variant declaration (#2108) could not read the
	// installed version, so it cannot tell which artifact to write. Only
	// SelectVariant reports it: a single-artifact gate fails open on an
	// unknown version instead (cliversion.AtLeast).
	VersionUnknown
)

// Permits reports whether an install may proceed at the given installed
// version, and when it may not, why.
//
// Pure comparison — resolving `installed` (reading a transcript, running a
// binary) belongs to the caller, which keeps process execution out of the
// domain. An unknown or unparseable version permits the install: see
// cliversion.AtLeast for why unknown fails open rather than closed.
func (g *VersionGate) Permits(installed string) (bool, string) {
	bound, why := g.Check(installed)
	return bound == WithinBounds, why
}

// Check is Permits that also says WHICH bound refused, so a caller can act on
// the difference (#2105): PermissionService removes an earlier install on a
// ceiling refusal and never on a floor refusal.
func (g *VersionGate) Check(installed string) (VersionBound, string) {
	if g == nil {
		return WithinBounds, ""
	}
	// The unknown-fails-open decision is AtLeast's and is encoded there once:
	// it reports ok=true, known=false for anything it could not read — an
	// undeclared (empty) bound included, so neither branch needs its own
	// emptiness guard. Re-deriving that here would mean two places decide the
	// direction and the contract arm that claims to pin it would only be
	// pinning this copy. The ceiling therefore refuses only on known && ok.
	if ok, _ := cliversion.AtLeast(installed, g.Min); !ok {
		return BelowFloor, fmt.Sprintf(
			"installed CLI is %s, which is older than the %s required by the hook events this installs; "+
				"nothing was written — upgrade the CLI and grant again",
			installed, g.Min)
	}
	if ok, known := cliversion.AtLeast(installed, g.Max); known && ok {
		return AtOrAboveCeiling, fmt.Sprintf(
			"installed CLI is %s, and this hook install supports only versions below %s%s; "+
				"nothing was written",
			installed, g.Max, unsupportedMajor(g.Max))
	}
	return WithinBounds, ""
}

// Bounded reports whether the gate declares any bound at all — a floor, a
// ceiling, or both. It is the one answer to "is there a gate to enforce?", so
// a caller does not re-derive it from the fields: PermissionService asked
// `Min != ""` before the ceiling existed (#2105), which would have skipped a
// ceiling-only gate without a word.
func (g *VersionGate) Bounded() bool {
	return g != nil && (g.Min != "" || g.Max != "")
}

// unsupportedMajor renders " (N.x is not supported yet)" for a ceiling that is
// a major boundary, which is the case a ceiling exists for — the user reads
// "2.x" more readily than "2.0.0". Any other ceiling renders nothing extra.
func unsupportedMajor(ceiling string) string {
	v, ok := cliversion.Parse(ceiling)
	if !ok || v.Minor != 0 || v.Patch != 0 {
		return ""
	}
	return fmt.Sprintf(" (%d.x is not supported yet)", v.Major)
}

// unreadable renders why a version could not be used, for VersionUnknown's
// refusal: an empty one was never learnt, anything else did not parse.
func unreadable(installed string) string {
	if installed == "" {
		return "could not be learnt"
	}
	return fmt.Sprintf("%q is not a version", installed)
}

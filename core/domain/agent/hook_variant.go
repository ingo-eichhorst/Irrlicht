package agent

import (
	"fmt"
	"strings"

	"irrlicht/core/pkg/cliversion"
)

// HookVariant is one per-major artifact of a hook install (#2108): the range
// of upstream CLI versions it installs at, the events it subscribes to, and
// the closures that install and verify it. See ManagedUserFile.Variants.
type HookVariant struct {
	// Min is the lowest CLI version this artifact installs at (inclusive) and
	// Max the first one it does not (exclusive). The same convention as
	// VersionGate's: Min is the version the artifact was measured against
	// rather than one bisected backward, and Max is the first version known to
	// reject it.
	Min string
	Max string

	// Events is every hook event this artifact subscribes to — the installer's
	// own slice, never a copy, so the consent copy and the contracts that
	// grade it read the list the artifact is built from.
	Events []string

	// Since maps each of Events to the CLI version it is known to exist at.
	// Min must cover every entry (contracttesting.AssertHookVersionGate).
	Since map[string]string

	// Apply writes this artifact at ManagedUserFile.Path, rewriting another
	// variant's file there in place. Verify reports, read-only, whether the
	// file there is THIS artifact as it would be written now: another
	// variant's file reads Stale, which is what makes the #1372 re-verification
	// rewrite it after an upgrade.
	Apply  func() error
	Verify func() (HookEntryStatus, error)
}

// gate is the variant's range as a VersionGate, so a variant's bounds are
// compared by the one comparison every single-artifact gate uses.
func (v *HookVariant) gate() *VersionGate {
	return &VersionGate{Min: v.Min, Max: v.Max}
}

// SelectVariant decides what an install at the installed version does (#2108):
// which variant it writes, or which bound refused it and why. A declaration
// with no Variants answers exactly as VersionGate.Check does and selects
// nothing — its own Apply is the install.
//
// For a variant declaration, in order:
//
//   - The envelope (Version) is checked first, with Check's own rules: below
//     its floor is BelowFloor, at or above its ceiling is AtOrAboveCeiling.
//   - An unreadable version is VersionUnknown. Check fails open on it, and a
//     single artifact may: the one file it writes is the only one there is.
//     Two artifacts cannot, because guessing the major wrong writes exactly
//     the file the other major rejects — opencode 2.x's `failed to load
//     plugin` on every load, measured in #2104 item 10.
//   - A version inside a variant's range selects that variant.
//   - A version between two variants — at or above one's ceiling, below the
//     next one's floor — is AtOrAboveCeiling of the lower one: that lower
//     artifact is the file an earlier install may have left, and its ceiling
//     says the CLI rejects it, so the removal a ceiling refusal triggers is
//     the one PermissionService already makes (#2105).
//
// The variants' order is irrelevant, and so is whether they are disjoint:
// overlap is a declaration error contracttesting.AssertHookVersionGate
// reports, and this returns the first match rather than deciding between two.
func (f *ManagedUserFile) SelectVariant(installed string) (*HookVariant, VersionBound, string) {
	if f == nil {
		return nil, WithinBounds, ""
	}
	if bound, why := f.Version.Check(installed); bound != WithinBounds || len(f.Variants) == 0 {
		return nil, bound, why
	}
	if _, ok := cliversion.Parse(installed); !ok {
		return nil, VersionUnknown, fmt.Sprintf(
			"the installed CLI's version %s, so which of the %d hook artifacts this permission "+
				"installs (%s) it loads is unknown; nothing was written — a wrong guess writes the file "+
				"the other major rejects",
			unreadable(installed), len(f.Variants), f.variantRanges())
	}
	inside, lower, upper := f.placeAmongVariants(installed)
	if inside != nil {
		return inside, WithinBounds, ""
	}
	if lower == nil {
		return nil, BelowFloor, fmt.Sprintf(
			"installed CLI is %s, which is older than %s, the floor of the oldest hook artifact this "+
				"permission installs; nothing was written — upgrade the CLI and grant again",
			installed, upper.Min)
	}
	next := ""
	if upper != nil {
		next = fmt.Sprintf(", and older than %s, where the next one starts", upper.Min)
	}
	return nil, AtOrAboveCeiling, fmt.Sprintf(
		"installed CLI is %s, which is at or above %s, the ceiling of the hook artifact for %s%s; "+
			"nothing was written",
		installed, lower.Max, lower.Range(), next)
}

// placeAmongVariants locates installed among the variants: the one whose range
// holds it, or else its neighbours — the variant with the highest ceiling at or
// below it (lower) and the one with the lowest floor above it (upper).
func (f *ManagedUserFile) placeAmongVariants(installed string) (inside, lower, upper *HookVariant) {
	for i := range f.Variants {
		v := &f.Variants[i]
		switch bound, _ := v.gate().Check(installed); bound {
		case WithinBounds:
			return v, nil, nil
		case AtOrAboveCeiling:
			if lower == nil || cliversion.Less(lower.Max, v.Max) {
				lower = v
			}
		case BelowFloor:
			if upper == nil || cliversion.Less(v.Min, upper.Min) {
				upper = v
			}
		}
	}
	return nil, lower, upper
}

// variantRanges renders every variant's range, e.g. "1.14.50 up to 2.0.0,
// 2.1.4 up to 3.0.0", for a refusal that has to name them all.
func (f *ManagedUserFile) variantRanges() string {
	ranges := make([]string, len(f.Variants))
	for i := range f.Variants {
		ranges[i] = f.Variants[i].Range()
	}
	return strings.Join(ranges, ", ")
}

// Range renders the variant's version range for a refusal or a log line,
// e.g. "2.1.4 up to 3.0.0", or "2.1.4 or newer" with no ceiling.
func (v *HookVariant) Range() string {
	if v.Max == "" {
		return v.Min + " or newer"
	}
	return v.Min + " up to " + v.Max
}

// VariantEvents is every variant's events, each once, in declaration order —
// the union the consent copy must name and what a check that cannot tell
// which variant applies reports.
func (f *ManagedUserFile) VariantEvents() []string {
	var events []string
	seen := map[string]bool{}
	for _, v := range f.Variants {
		for _, e := range v.Events {
			if !seen[e] {
				seen[e] = true
				events = append(events, e)
			}
		}
	}
	return events
}

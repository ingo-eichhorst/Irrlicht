package services

import (
	"context"
	"fmt"

	"irrlicht/core/domain/agent"
)

// reverifyTarget is one hook install to watch. Resolved once at construction:
// the declaration is static and the config path is HOME-derived, so re-deriving
// it per pass would buy nothing and could disagree with itself.
type reverifyTarget struct {
	adapter    string
	permKey    string
	configPath string
	verify     func() (agent.HookEntryStatus, error)
	// variants is the declaration of a permission that writes a different
	// artifact per upstream major (#2108), nil for every other target. Such a
	// target is verified against the variant its installed version selects,
	// never against verify — see verifyTarget.
	variants *agent.ManagedUserFile
}

func (t reverifyTarget) id() string { return t.adapter + "/" + t.permKey }

// reverifyTargetFor builds the target for one permission, or reports false
// when it declares nothing to re-verify: no managed file, or neither a Verify
// nor per-major variants (#2108).
func reverifyTargetFor(adapter string, p agent.Permission) (reverifyTarget, bool) {
	if p.Writes == nil || (p.Writes.Verify == nil && len(p.Writes.Variants) == 0) {
		return reverifyTarget{}, false
	}
	t := reverifyTarget{adapter: adapter, permKey: p.Key, verify: p.Writes.Verify}
	if len(p.Writes.Variants) > 0 {
		t.variants = p.Writes
	}
	if p.Writes.Path != nil {
		// Best effort: an unresolvable path costs the row its actionability,
		// not the loop its function.
		if path, err := p.Writes.Path(); err == nil {
			t.configPath = path
		}
	}
	return t, true
}

// verifyTarget reads one target's install, without writing anything.
//
// A variant declaration (#2108) is checked against the variant its installed
// version selects, and that version is resolved by the same function the
// install resolves it with (resolveInstalledVersion) under the same consent this
// pass already holds — so a 1.x plugin file under an opencode that has since
// become 2.x reads Stale here and the repair (hook_reverify_repair.go) rewrites
// it, within one pass rather than at the next daemon start. upgrade then names
// that change, so the repair is reported as one rather than as someone else's
// rewrite.
//
// A version that selects no variant reads as unselectedStatus says.
func verifyTarget(ctx context.Context, t reverifyTarget, granted func(string, string) bool) (status agent.HookEntryStatus, upgrade string, err error) {
	if t.variants == nil {
		status, err = t.verify()
		return status, "", err
	}
	// A failed probe needs no line here: a repair runs the install's own
	// resolution, which logs it.
	installed, _ := resolveInstalledVersion(ctx, granted, t.adapter, t.variants)
	variant, bound, _ := t.variants.SelectVariant(installed)
	if variant == nil {
		status, err = unselectedStatus(t.variants, bound)
		return status, "", err
	}
	if variant.Verify == nil {
		return agent.HookEntryStatus{}, "", fmt.Errorf("the selected hook artifact (%s) declares no Verify", variant.Range())
	}
	status, err = variant.Verify()
	if err != nil || status.Intact() {
		return status, "", err
	}
	// A failed read here only costs the label: the status above stands.
	if current, _ := currentVariant(t.variants); current != nil && current != variant {
		upgrade = fmt.Sprintf("the installed CLI is %s, so the hook artifact for %s replaces the current one for %s (#2108)",
			installed, variant.Range(), current.Range())
	}
	return status, upgrade, nil
}

// unselectedStatus is what a variant target reads when its installed version
// selects no variant: damage only where a repair could change something,
// because a repair here runs into the same refusal the install did, and a
// refusal it records becomes the permission's effect error — the wizard's
// "granted but NOT applied" — until the next successful apply.
//
//   - VersionUnknown: intact while some variant's artifact is installed and
//     current, which the install keeps (hookVersionRefusal). An unreadable
//     version for one pass — a probe launchd's PATH cannot reach, a store read
//     timing out during a migration — must not turn a working install into a
//     recorded failure. With none current, every event reads Missing, and the
//     repair records the truthful refusal: nothing is installed and the major
//     is unknown.
//   - AtOrAboveCeiling (above the highest variant, or between two): Stale while
//     a file of ours is there, so the repair removes it; intact once it is
//     gone, leaving the refusal the removal recorded as the effect error.
//   - BelowFloor: intact. A floor refusal removes nothing (#2105), so a
//     repair could only record the refusal again on every back-off.
//
// A variant Verify that cannot read the file is returned as the error, which
// the loop records as unreadable — the same outcome a selected variant's
// failed Verify gets — never as intact.
func unselectedStatus(w *agent.ManagedUserFile, bound agent.VersionBound) (agent.HookEntryStatus, error) {
	switch bound {
	case agent.VersionUnknown:
		current, err := currentVariant(w)
		if err != nil || current != nil {
			return agent.HookEntryStatus{}, err
		}
		return agent.HookEntryStatus{Missing: w.VariantEvents()}, nil
	case agent.AtOrAboveCeiling:
		present, err := oursPresent(w)
		if err != nil || !present {
			return agent.HookEntryStatus{}, err
		}
		return agent.HookEntryStatus{Stale: w.VariantEvents()}, nil
	}
	return agent.HookEntryStatus{}, nil
}

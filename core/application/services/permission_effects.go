package services

import (
	"context"
	"fmt"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// runEffects executes consent effects sequentially under effectMu (NOT
// under s.mu — Granted() must never wait on file I/O; effectMu keeps two
// concurrent Answer batches from racing the same installer). Modify-kind
// permissions run their Apply/Remove closures; observe-kind permissions
// start/stop the agent's watchers — and may additionally carry
// Apply/Remove closures when their monitoring isn't watcher-factory based
// (the Gas Town orchestrator). Effect errors are logged and recorded on
// the permission (surfacing in Snapshot as EffectError), never propagated
// — the recorded state stands, the user's consent is never rolled back by
// a failed effect, and effects are re-applied on the next daemon start.
// It returns how many effects it actually RAN, which is not len(effects): an
// effect superseded while the batch waited on effectMu is skipped. Only the
// out-of-band #1372 repair reads the count, and it needs it — from outside,
// "skipped because consent went away" and "applied successfully" are otherwise
// indistinguishable, and the repair loop would bank a phantom re-install.
func (s *PermissionService) runEffects(effects []pendingEffect) int {
	if len(effects) == 0 {
		return 0
	}
	ran := 0
	s.effectMu.Lock()
	defer s.effectMu.Unlock()
	for _, e := range effects {
		// A conflicting answer may have superseded this effect while the
		// batch waited on effectMu: state mutations serialize under mu,
		// effect batches under effectMu, and the two orders can differ
		// when both surfaces answer the same permission near-
		// simultaneously. Skip stale effects so the executed side effects
		// always converge to the recorded state — the superseding answer
		// carries its own effect.
		s.mu.Lock()
		current := s.set.Get(e.agentName, e.perm.Key)
		s.mu.Unlock()
		if current != e.target {
			s.log.LogInfo("permissions", "", fmt.Sprintf("%s/%s: skipping stale %s effect (state is now %s)", e.agentName, e.perm.Key, e.target, current))
			continue
		}
		ran++
		s.runClosureEffect(e)
		if e.perm.Kind == permission.KindObserve {
			if e.target == permission.StateGranted {
				s.startWatching(e.agentName)
			} else {
				s.stopWatching(e.agentName)
			}
		}
	}
	return ran
}

// runClosureEffect runs the effect's Apply/Remove closure, if any, and
// records the outcome in effectErrs so the two wizards can render "granted
// but NOT applied, because <reason>" instead of a bare "granted" (#1362).
// The error is still logged and still not propagated — the recorded
// consent stands either way — but it is no longer the only trace.
//
// A declared upstream-version floor (agent.ManagedUserFile.Version, issue #1365)
// is checked here rather than inside each adapter's Apply closure, so an
// adapter joins the scheme by declaring a version string instead of by copying
// a function. It deliberately produces an ordinary effect error rather than a
// separate "skipped" concept, so #1362's surfacing carries it for free: the
// wizard renders "granted but NOT applied, because <the CLI is too old>", and
// because planAnswerLocked re-runs the effect when a re-answer finds a
// recorded failure, the refusal's own advice — upgrade the CLI and grant again
// — is literally the gesture that retries it.
//
// A declared ceiling (VersionGate.Max, issue #2105) is checked in the same
// place and refuses the same way, with one addition: a ceiling refusal also
// removes the file an earlier install left behind (removeAfterCeilingRefusal).
// A floor refusal removes nothing.
//
// A permission declaring per-major variants (ManagedUserFile.Variants, #2108)
// runs the SELECTED variant's Apply instead of its own: the version gate
// chooses the artifact as well as whether to write one.
func (s *PermissionService) runClosureEffect(e pendingEffect) {
	effect, verb := e.perm.Apply, "apply"
	if e.target != permission.StateGranted {
		effect, verb = e.perm.Remove, "remove"
	}
	// A nil closure records success: nothing can have failed, so any error
	// left over from the opposite verb is stale.
	var reason string
	if effect != nil {
		// Only granting is gated. Removing our entries from a config file is
		// always safe and always wanted, including on a CLI too old to have
		// understood them in the first place.
		err := error(nil)
		bound := agent.WithinBounds
		if e.target == permission.StateGranted {
			effect, bound, err = s.gateGrant(e)
		}
		if err == nil {
			err = effect()
		} else if bound == agent.AtOrAboveCeiling {
			err = s.removeAfterCeilingRefusal(e, err)
		}
		if err != nil {
			reason = err.Error()
			s.log.LogError("permissions", "", fmt.Sprintf("failed to %s %s/%s: %v", verb, e.agentName, e.perm.Key, err))
		} else {
			s.log.LogInfo("permissions", "", fmt.Sprintf("%s/%s: %sd", e.agentName, e.perm.Key, verb))
		}
	}
	s.recordEffectResult(e, reason)
}

// gateGrant decides whether a grant's Apply may run, and which one: the
// permission's own, or for a per-major declaration (#2108) the selected
// variant's. On a refusal it returns the error and the bound that refused, and
// no effect.
//
// Home guard before version gate: the version gate may shell out to probe the
// CLI, and there is no reason to pay for that on an install that is about to be
// refused anyway.
func (s *PermissionService) gateGrant(e pendingEffect) (func() error, agent.VersionBound, error) {
	if err := s.sharedConfigRefusal(e.perm); err != nil {
		return nil, agent.WithinBounds, err
	}
	variant, bound, err := s.hookVersionRefusal(e.agentName, e.perm)
	if err != nil || variant == nil {
		return e.perm.Apply, bound, err
	}
	if variant.Apply == nil {
		// The registry tripwire refuses this declaration; failing the effect
		// here keeps one that slipped through from panicking the consent path.
		return nil, bound, fmt.Errorf("the selected hook artifact (%s) declares no Apply", variant.Range())
	}
	return variant.Apply, bound, nil
}

// recordEffectResult stores this permission's effect outcome; the empty
// string means "succeeded", which is also how a missing key reads, so both
// consumers need no special case. Callers hold effectMu, never mu — and
// call this only AFTER the closure returns, so no file I/O is ever in
// flight while s.mu is held.
func (s *PermissionService) recordEffectResult(e pendingEffect, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.effectErrs[effectKey(e.agentName, e.perm.Key)] = reason
}

// effectFailed reports whether the permission's last consent effect failed.
// Caller holds s.mu.
func (s *PermissionService) effectFailedLocked(agentName, permKey string) bool {
	return s.effectErrs[effectKey(agentName, permKey)] != ""
}

// effectContext is the daemon-lifetime context effects run under, so a
// shutdown mid-probe cancels it rather than leaving a process to time out.
// Start sets parent; a service constructed without one (tests) falls back to
// Background.
//
// Takes s.mu because Start writes parent under it. Callers hold effectMu,
// never mu, so this respects the documented lock order (effectMu before mu)
// — and it is released before the probe runs, so no exec ever happens with
// the hot Granted() gate's mutex held.
func (s *PermissionService) effectContext() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.parent != nil {
		return s.parent
	}
	return context.Background()
}

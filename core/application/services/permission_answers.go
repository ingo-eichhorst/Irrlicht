package services

import (
	"fmt"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/permission"
	"irrlicht/core/ports/outbound"
)

// anyPendingLocked reports whether any declared permission is still
// unanswered. Caller holds s.mu.
func (s *PermissionService) anyPendingLocked() bool {
	for _, a := range s.agents {
		for _, p := range a.Permissions {
			if s.set.Get(a.Identity.Name, p.Key) == permission.StatePending {
				return true
			}
		}
	}
	return false
}

// Granted reports whether the agent/key permission is currently granted.
// Used as the consent gate by the hook/statusline HTTP handlers.
func (s *PermissionService) Granted(agentName, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.set.Get(agentName, key) == permission.StateGranted
}

// Snapshot returns the full consent state for GET /api/v1/permissions.
func (s *PermissionService) Snapshot() PermissionsSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := PermissionsSnapshot{Mode: s.mode}
	for _, a := range s.agents {
		if len(a.Permissions) == 0 {
			continue
		}
		ap, unapplied := s.agentViewLocked(a)
		out.Agents = append(out.Agents, ap)
		out.UnappliedGrants = append(out.UnappliedGrants, unapplied...)
	}
	return out
}

// agentViewLocked projects one agent's permissions, returning both the
// per-agent view and that agent's contribution to the snapshot-wide
// UnappliedGrants aggregate. The two are built in one pass because they read
// the same two lookups per permission. Caller holds s.mu.
func (s *PermissionService) agentViewLocked(a agent.Agent) (AgentPermissions, []UnappliedGrant) {
	ap := AgentPermissions{
		Name:        a.Identity.Name,
		DisplayName: a.Identity.DisplayName,
		Detected:    s.detected[a.Identity.Name],
	}
	var unapplied []UnappliedGrant
	for _, p := range a.Permissions {
		state := s.set.Get(a.Identity.Name, p.Key)
		reason := s.effectErrs[effectKey(a.Identity.Name, p.Key)]
		ap.Permissions = append(ap.Permissions, PermissionView{
			Key:             p.Key,
			Kind:            string(p.Kind),
			State:           string(state),
			Title:           p.Title,
			FeatureUnlocked: p.FeatureUnlocked,
			Touches:         p.Touches,
			Detail:          p.Detail,
			EffectError:     reason,
		})
		// Granted-only: see UnappliedGrants for why a failed Remove and a
		// pending permission (which CAN carry an effect error) are both
		// excluded.
		if state == permission.StateGranted && reason != "" {
			unapplied = append(unapplied, UnappliedGrant{
				Agent:            a.Identity.Name,
				AgentDisplayName: a.Identity.DisplayName,
				Key:              p.Key,
				Title:            p.Title,
				Reason:           reason,
			})
		}
	}
	return ap, unapplied
}

// Answer applies a batch of user decisions: state is recorded, modify
// effects are applied/undone, observe watchers are started/stopped, the
// set is persisted, and a permissions_updated broadcast dismisses the
// wizard on whichever surface didn't answer. Re-answering with the same
// state is a no-op, so the losing surface's duplicate submission is
// harmless — unless that permission's effect FAILED, in which case the
// identical answer is a deliberate retry and re-runs the closure (#1362).
// Returns ErrUnknownPermission (wrapped) when any entry names an
// undeclared agent/permission pair; nothing is applied in that case.
//
// State mutation happens under s.mu, but effects, persistence, and the
// broadcast run after release — Granted() gates every hook/statusline
// POST and must never wait on file I/O. In grant-all mode nothing is
// persisted: the auto-granted set is in-memory only, and saving it here
// would leak every auto-grant into a later ask-mode daemon's state.
func (s *PermissionService) Answer(answers []PermissionAnswer) error {
	if len(answers) == 0 {
		return nil
	}
	// Held for the whole mutate-then-Save, so a concurrent ReloadFromStore
	// cannot read the pre-answer file and adopt it back over this decision.
	// See the storeMu field comment.
	s.storeMu.Lock()
	defer s.storeMu.Unlock()

	s.mu.Lock()

	// Validate the whole batch before mutating so a malformed entry can't
	// half-apply.
	perms := make([]agent.Permission, len(answers))
	for i, ans := range answers {
		p, ok := s.declared(ans.Agent, ans.Permission)
		if !ok {
			s.mu.Unlock()
			return fmt.Errorf("%w: %s/%s", ErrUnknownPermission, ans.Agent, ans.Permission)
		}
		perms[i] = p
	}

	var effects []pendingEffect
	var logLines []string
	stateChanged := false
	for i, ans := range answers {
		target := permission.StateDenied
		if ans.Grant {
			target = permission.StateGranted
		}
		before := s.set.Get(ans.Agent, ans.Permission)
		moved, run := s.planAnswerLocked(ans.Agent, ans.Permission, target)
		if !run {
			continue
		}
		stateChanged = stateChanged || moved
		logLines = append(logLines, answerLogLine(ans, before, target))
		effects = append(effects, pendingEffect{ans.Agent, perms[i], target})
	}
	// A pure retry re-runs the effect without moving any state, so there is
	// nothing new to write — persisting a byte-identical set would be waste.
	var toSave permission.Set
	if stateChanged && s.mode != config.PermissionModeGrantAll {
		toSave = s.set.Clone()
	}
	s.mu.Unlock()

	if len(effects) == 0 {
		return nil
	}
	// The answers first, then what came of them.
	for _, line := range logLines {
		s.log.LogInfo("permissions", "", line)
	}
	s.runEffects(effects)
	if toSave != nil {
		if err := s.store.Save(toSave); err != nil {
			s.log.LogError("permissions", "", fmt.Sprintf("failed to persist permission state: %v", err))
		}
	}
	s.push.Broadcast(outbound.PushMessage{Type: outbound.PushTypePermissionsUpdated})
	return nil
}

// answerLogLine is the log line for one answer that changed something: the
// permission, the decision and the state it replaced. The effect logs its own
// line, but a permission without a closure has none, and an effect that fails
// says what went wrong rather than what was decided. An answer that repeats
// the current state is a retry of a failed effect; see planAnswerLocked.
func answerLogLine(ans PermissionAnswer, before, after permission.State) string {
	if before == after {
		return fmt.Sprintf("%s: answered %s again, retrying its failed effect", effectKey(ans.Agent, ans.Permission), after)
	}
	return fmt.Sprintf("%s: answered %s (was %s)", effectKey(ans.Agent, ans.Permission), after, before)
}

// ReloadFromStore re-reads the persisted consent store and adopts it as the
// in-memory truth, running the effect for every permission whose state moved
// and broadcasting permissions_updated so both wizards re-render. It reports
// how many permissions changed.
//
// This is the daemon's answer to consent being changed by ANOTHER PROCESS
// (#1425). `irrlichd --uninstall-hooks` is a separate, short-lived process: it
// removes the entries and writes "denied" into permissions.json, but before
// this existed the running daemon had read that store exactly once, at startup
// in NewPermissionService, so its in-memory set still said "granted" —
// and #1372's re-verification loop, which asks that in-memory gate on a timer,
// re-installed the entries within one interval. The user ran a command whose
// entire purpose is "remove these" and they came back.
//
// The semantics are deliberately "what a restart would do, without the
// restart": a daemon starting now would read this same file and believe it, so
// there is no third state to reason about, and nothing here can be reached by
// a caller that could not equally have restarted the daemon.
//
// It does NOT write — the store is the input, never the output — and it is
// serialized against Answer by storeMu, held across both the Load and the
// adopt. Not writing is on its own NOT enough to make the two safe together;
// see the storeMu field comment for the interleaving and the lock order.
//
// #570 is not weakened, in three separate ways. Every "granted" it can produce
// came out of the store, i.e. out of an answer the user actually gave and the
// daemon actually persisted; a pair absent from the store reads as pending via
// Set.Get, so an emptied or truncated file revokes rather than opens; and only
// DECLARED permissions are considered, so an unrecognized key in the file
// grants nothing. Reloading is not re-consenting.
//
// Grant-all mode is a deliberate no-op. Its grants are in-memory only and
// never persisted (see Start), so adopting the store would revoke every one of
// them and leave a recording or demo daemon monitoring nothing.
func (s *PermissionService) ReloadFromStore() (int, error) {
	if s.mode == config.PermissionModeGrantAll {
		return 0, nil
	}
	s.storeMu.Lock()
	defer s.storeMu.Unlock()

	stored, err := s.store.Load()
	if err != nil {
		s.log.LogError("permissions", "", fmt.Sprintf("failed to reload permission state (keeping the state in memory): %v", err))
		return 0, err
	}

	var effects []pendingEffect
	s.mu.Lock()
	for _, a := range s.agents {
		for _, p := range a.Permissions {
			want := stored.Get(a.Identity.Name, p.Key)
			if s.set.Get(a.Identity.Name, p.Key) == want {
				continue
			}
			s.set.Put(a.Identity.Name, p.Key, want)
			// One effect per moved permission, so len(effects) IS the change
			// count — no second running total to keep in step. A move to
			// pending runs the Remove closure and stops watchers, same as a
			// denial: runClosureEffect treats every non-granted target as
			// "remove", the fail-safe direction for a permission that has
			// stopped saying yes.
			effects = append(effects, pendingEffect{a.Identity.Name, p, want})
		}
	}
	s.mu.Unlock()

	if len(effects) == 0 {
		return 0, nil
	}
	s.runEffects(effects)
	s.push.Broadcast(outbound.PushMessage{Type: outbound.PushTypePermissionsUpdated})
	s.log.LogInfo("permissions", "", fmt.Sprintf("reloaded consent from the store: %d permission(s) changed", len(effects)))
	return len(effects), nil
}

// planAnswerLocked records one answer and reports (stateMoved, runEffect).
//
// A same-state re-answer is normally a no-op, so the losing surface's
// duplicate submission is harmless — EXCEPT when this permission's effect
// failed, in which case the identical answer is the user hitting Retry and
// must re-run the closure (#1362). Without that exception a grant whose
// Apply failed could only be retried by revoking and re-granting, the
// workaround the issue rules out. A retry moves no state, so it also tells
// the caller there is nothing new to persist.
//
// Caller holds s.mu.
func (s *PermissionService) planAnswerLocked(agentName, key string, target permission.State) (moved, run bool) {
	if s.set.Get(agentName, key) != target {
		s.set.Put(agentName, key, target)
		return true, true
	}
	return false, s.effectFailedLocked(agentName, key)
}

// declared returns the declaration for the agent/key pair.
func (s *PermissionService) declared(agentName, key string) (agent.Permission, bool) {
	for _, a := range s.agents {
		if a.Identity.Name != agentName {
			continue
		}
		for _, p := range a.Permissions {
			if p.Key == key {
				return p, true
			}
		}
	}
	return agent.Permission{}, false
}

// ObserveGranted reports whether the agent's observe-kind permission is
// granted. This is the per-adapter consent gate for transcript reads that
// happen OUTSIDE the watcher path — the detector's startup seed and its
// stale-session refresh both re-read persisted sessions' transcripts and
// must honor consent too. Unknown adapters (or agents with no observe
// permission) read as not granted: consent-first defaults closed.
func (s *PermissionService) ObserveGranted(agentName string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.agents {
		if a.Identity.Name != agentName {
			continue
		}
		for _, p := range a.Permissions {
			if p.Kind == permission.KindObserve {
				return s.set.Get(agentName, p.Key) == permission.StateGranted
			}
		}
	}
	return false
}

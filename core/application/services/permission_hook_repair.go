package services

import (
	"errors"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// HookChannelReady reports whether agentName's hook channel is EXPECTED to
// deliver: it declares at least one hook-install permission that is granted and
// whose apply effect did not fail (issue #1368).
//
// This is the daemon's best knowledge that our entries are in the agent's
// config, and it is deliberately built from what the daemon DID rather than
// from re-reading the file. Re-reading would cost a JSON parse per turn on the
// classify path, and it would answer a different question anyway — #1372's
// question, "are the entries still there", which is a separate diagnosis with a
// separate fix.
//
// The effect-failure term is load-bearing, not defensive. A granted permission
// whose Apply failed means the user said yes and the hooks are NOT installed
// (#1362), so this must read false — see hook_liveness.go's header for why
// convicting that channel of silence would report a known failure in weaker
// words and against the wrong issue.
func (s *PermissionService) HookChannelReady(agentName string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.agents {
		if a.Identity.Name != agentName {
			continue
		}
		for _, p := range a.Permissions {
			// Narrowed to the hooks key, not merely "declares a managed
			// file": #1383 widened Writes to every shared user-owned file a
			// permission writes, so claudecode's statusline and instruction
			// blocks (and kitty's remote-control patch) now declare one too.
			// Asking only "is some managed file granted" would report the
			// hook channel ready on an adapter whose hooks were denied.
			if p.Key != agent.HooksPermissionKey || p.Writes == nil {
				continue
			}
			if s.set.Get(agentName, p.Key) == permission.StateGranted && !s.effectFailedLocked(agentName, p.Key) {
				return true
			}
		}
	}
	return false
}

// RepairGrantedHookInstall re-runs one hook permission's install effect out of
// band, for the periodic entry re-verification loop (issue #1372).
//
// It reports whether the effect was ATTEMPTED, and if so whether it succeeded.
// attempted=false is the consent refusal — the permission is not currently
// granted, is unknown, or declares no hook install — and it is not an error:
// declining to write is the correct outcome, not a failure to be retried.
//
// There are two consent checks on this path and they cover different windows.
// The pre-check below refuses every ordinary revoked caller before it ever
// queues anything — but that refusal is NOT independently visible in a
// write-observing test (issue #1751, mutation-verified via tools/mutate.sh):
// runEffects' re-read (gate 3, permission_effects.go) re-derives the identical fact from the
// same recorded state, immediately before the closure runs, against the same
// hardcoded target (StateGranted) this function always passes. Deleting the
// pre-check alone therefore leaves every Apply/Remove/attempted/err assertion
// in core/application/services and core/adapters/inbound/agents/kirocli green
// — see hook_reverify_gate_internal_test.go's header for why no test can ever
// tell the two apart by their output.
//
// What the pre-check alone buys, and the one thing a test CAN pin
// (TestRepairGrantedHookInstall_DoesNotContendForEffectMuWhenNotGranted), is
// CONTENTION: a repair for a permission that was never granted must never
// take effectMu at all, because the write that would follow may have to wait
// on that mutex first — behind an in-flight wizard answer, for however long
// that answer's own effect takes. So the write itself is not performed here:
// it goes through runEffects, exactly as a wizard answer does, which means the
// background repair inherits every guarantee the interactive path already had
// and cannot drift from it:
//
//   - runEffects takes effectMu, so a repair cannot race a concurrent Answer
//     batch into the same installer;
//   - under effectMu it re-reads the recorded state and SKIPS any effect whose
//     target no longer matches. That third read is what makes revocation
//     authoritative rather than eventually noticed: consent withdrawn at any
//     point before the closure runs means the closure does not run, and the
//     skip is logged. It is the only one of the three that a user revoking
//     WHILE a repair waits on the lock can be caught by, and
//     TestRunEffects_SkipsAGrantEffectWhoseStateIsNoLongerGranted pins it;
//   - runClosureEffect consults the declared version floor (#1365) before
//     applying, so a repair cannot install into a CLI too old for the entries;
//   - the outcome lands in effectErrs, so a repair that FAILS surfaces as the
//     permission's EffectError and is retried by the user re-answering — the
//     #1362 mechanism, not a second one. That also drops HookChannelReady to
//     false, which correctly disarms #1368's liveness watchdog for an adapter
//     whose install is known broken.
//
// The pre-check below also keeps the common case — nothing granted, nothing to
// do — off effectMu entirely, so an unanswered wizard costs the loop one map
// read per pass rather than a lock and a log line.
func (s *PermissionService) RepairGrantedHookInstall(agentName, key string) (bool, error) {
	s.mu.Lock()
	perm, found := s.hookPermission(agentName, key)
	granted := found && s.set.Get(agentName, key) == permission.StateGranted
	s.mu.Unlock()
	if !granted || perm.Apply == nil {
		return false, nil
	}

	if ran := s.runEffects([]pendingEffect{{agentName: agentName, perm: perm, target: permission.StateGranted}}); ran == 0 {
		// Gate 3 fired: consent went away while this repair waited on effectMu,
		// so nothing was written. Report it as NOT ATTEMPTED, which is what the
		// caller means by that word — the alternative is worse than cosmetic.
		// effectErrs is untouched by a skip, so the read below would return ""
		// (or, worse, a stale error from a previous attempt) and the loop would
		// bank a repair that never happened: a lifetime counter, a log line
		// blaming something outside irrlicht for a deletion, and an armed
		// back-off, all describing a write the service refused to make.
		return false, nil
	}

	// Read the outcome out of the same slot the interactive path writes, rather
	// than having runEffects hand it back: one recorded truth, which is what the
	// wizard renders and what HookChannelReady reads.
	s.mu.Lock()
	reason := s.effectErrs[effectKey(agentName, key)]
	s.mu.Unlock()
	if reason != "" {
		return true, errors.New(reason)
	}
	return true, nil
}

// hookPermission resolves one agent's HOOK-INSTALL permission by key.
//
// A thin filter over declared() rather than a second registry walk: two copies
// of "find the permission named key on the agent named agentName" would be two
// places to keep in step, and the filter is the only part that is actually
// specific to this caller.
//
// The filter is the point. Restricted to modify-kind permissions under the
// hooks key that declare a managed user file, so RepairGrantedHookInstall can
// never be used to re-run an arbitrary effect by name: the re-verification
// loop is allowed to repair hook installs and nothing else. The hooks-key
// clause is load-bearing since #1383 widened Writes from "the hook config" to
// every managed user file — without it this would also admit the instruction
// and kitty permissions, which is precisely the arbitrary-effect re-run the
// filter exists to prevent.
//
// Takes no lock and needs none — s.agents is written once at construction and
// only read after. Named without the Locked suffix for that reason.
func (s *PermissionService) hookPermission(agentName, key string) (agent.Permission, bool) {
	p, ok := s.declared(agentName, key)
	if !ok || p.Writes == nil || p.Key != agent.HooksPermissionKey || p.Kind != permission.KindModify {
		return agent.Permission{}, false
	}
	return p, true
}

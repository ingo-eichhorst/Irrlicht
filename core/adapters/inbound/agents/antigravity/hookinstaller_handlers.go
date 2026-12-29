package antigravity

import "fmt"

// ourNamedHook returns the named-hook object irrlicht owns, creating an empty
// one when the document has none.
//
// A top-level "irrlicht" key holding something that is NOT an object is a
// refusal, not something to overwrite: this is a hand-editable file irrlicht
// does not own, and replacing a value we cannot model would destroy content
// the user meant to keep. It surfaces as #1362's "granted but NOT applied,
// because <this message>", which is the honest outcome and the same trade pi's
// installer makes for a foreign file at its path.
func ourNamedHook(doc map[string]interface{}) (map[string]interface{}, error) {
	existing, present := doc[hookName]
	if !present {
		return map[string]interface{}{}, nil
	}
	ours, ok := existing.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf(
			"antigravity: the %q key in the hooks file is a %T, not a hook object; refusing to overwrite it",
			hookName, existing)
	}
	return ours, nil
}

// reconcileHandlers brings one event's handler array in line with what this
// daemon would install, and reports whether it changed anything.
//
// Every handler that is not ours is preserved, in order. Upstream merges and
// runs multiple named hooks for an event sequentially, so a foreign handler
// sitting in OUR named hook's array is unusual but harmless, and deleting it
// would be irrlicht editing a user's configuration for no reason. Exactly one
// of ours survives: the first is rewritten in place when stale, and any
// further copies are dropped, because two irrlicht handlers on one event mean
// two beacon spawns per turn.
func reconcileHandlers(handlers []interface{}, beacon string) ([]interface{}, bool) {
	next := make([]interface{}, 0, len(handlers)+1)
	changed := false
	found := false

	for _, h := range handlers {
		handler, ok := h.(map[string]interface{})
		if !ok || !isOurs(handler) {
			next = append(next, h)
			continue
		}
		if found {
			// A duplicate of ours. Drop it.
			changed = true
			continue
		}
		found = true
		if entryIsCanonical(handler) {
			next = append(next, h)
			continue
		}
		next = append(next, hookEntry(beacon))
		changed = true
	}

	if !found {
		next = append(next, hookEntry(beacon))
		changed = true
	}
	return next, changed
}

// inspectHandlers reports what one event's handler array holds: whether any
// handler of ours is present at all, and whether the array is already in the
// shape reconcileHandlers would leave it in.
//
// It is the single definition both EnsureHooksInstalled and
// VerifyHooksInstalled read, for the reason hookjson's entryIsStale/
// matcherIsStale pair documents: two definitions of "this install is not what
// we would write today" drift, and both directions are live bugs — stricter
// than the repair is a loop that writes forever without converging, laxer is a
// clobbered install that reads healthy in the diagnostics bundle.
// TestVerifyAgreesWithEnsureInstalled pins the equivalence over a corpus
// rather than trusting this comment.
func inspectHandlers(handlers []interface{}) (found, current bool) {
	seen := 0
	current = true
	for _, h := range handlers {
		handler, ok := h.(map[string]interface{})
		if !ok || !isOurs(handler) {
			continue
		}
		seen++
		if seen > 1 || !entryIsCanonical(handler) {
			current = false
		}
	}
	return seen > 0, current
}

// dropOurHandlers removes every handler of ours from one event's array,
// preserving the rest in order.
func dropOurHandlers(handlers []interface{}) ([]interface{}, bool) {
	var kept []interface{}
	removed := false
	for _, h := range handlers {
		handler, ok := h.(map[string]interface{})
		if ok && isOurs(handler) {
			removed = true
			continue
		}
		kept = append(kept, h)
	}
	return kept, removed
}

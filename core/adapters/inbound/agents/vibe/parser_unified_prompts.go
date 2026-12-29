package vibe

import (
	"maps"
	"slices"

	"irrlicht/core/pkg/tailer"
)

// waitingCallbackKinds are the callback kinds that block on the user. approval
// is measured (the capture's touch prompt). user_input — a question waiting
// for an answer — is source-read: 3.1.5 session_protocol.py declares
// PublicCallbackKind = Literal["approval", "user_input"] and
// vibe/_session.py registers a question as "user_input". The stored kind is a
// free string, and BlockedSessionStatus's docstring says a private client tool
// or hook wait keeps the session running, so any other kind opens nothing.
var waitingCallbackKinds = map[string]bool{"approval": true, "user_input": true}

// openBlockedPrompt reads a blocked status. Source-read
// (session_protocol.py BlockedSessionStatus): it names the callback the
// session waits on. Not seen in the 3.1.5 journal.
func (p *Parser) openBlockedPrompt(status map[string]any, ev *tailer.ParsedEvent) {
	ev.EventType = "permission_requested"
	p.openCallback(jsonString(status, "callbackId"), ev)
}

// openCallback opens the prompt id on ev, unless id is empty.
func (p *Parser) openCallback(id string, ev *tailer.ParsedEvent) {
	if id == "" {
		return
	}
	ev.PermissionRequestIDs = append(ev.PermissionRequestIDs, id)
	if p.unified.openCallbacks == nil {
		p.unified.openCallbacks = make(map[string]struct{})
	}
	p.unified.openCallbacks[id] = struct{}{}
}

// closeOpen releases, at the turn end, the prompts this parser still holds
// open. The tailer clears open prompts on a user message
// (applyPermissionDeltas) and on a rotation reset, never at turn_done —
// unlike open tools, which it sweeps there.
//
// ASSUMED, not measured: the capture's answered approval resolved before the
// idle envelope, but a denial, cancel_turn, or an interrupt during a prompt
// were not captured. The idle envelope's activeCallbacks was empty every time
// (measured) and an idle session waits on nothing, so leaving an id open
// would pin the session in waiting until the next segment's fresh tailer, for
// no evidence that anything is still open.
func (p *Parser) closeOpen(ev *tailer.ParsedEvent) {
	ev.PermissionResolvedIDs = append(ev.PermissionResolvedIDs, slices.Sorted(maps.Keys(p.unified.openCallbacks))...)
	p.unified.openCallbacks = nil
}

// parseCallbackRegistered opens a prompt the user must answer.
func (p *Parser) parseCallbackRegistered(payload map[string]any, ev *tailer.ParsedEvent) {
	id := jsonString(payload, "callback_id")
	if id == "" || !waitingCallbackKinds[jsonString(payload, "kind")] {
		ev.Skip = true
		return
	}
	ev.EventType = "permission_requested"
	p.openCallback(id, ev)
}

// parseCallbackResolved closes a prompt this parser opened, whatever the
// answer: approve (measured) and deny both mean the user is no longer being
// waited on. A callback it never opened (another kind) is skipped.
func (p *Parser) parseCallbackResolved(payload map[string]any, ev *tailer.ParsedEvent) {
	id := jsonString(payload, "callback_id")
	if _, open := p.unified.openCallbacks[id]; !open {
		ev.Skip = true
		return
	}
	delete(p.unified.openCallbacks, id)
	ev.EventType = "permission_completed"
	ev.PermissionResolvedIDs = []string{id}
}

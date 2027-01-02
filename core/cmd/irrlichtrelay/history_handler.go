package main

import (
	"net/http"

	"irrlicht/core/adapters/inbound/history"
	"irrlicht/core/ports/outbound"
)

// handleHistory serves GET /api/v1/history: the Usage charts, machine by machine
// (#2385). The relay adds nothing up. Which machines count is the client's
// choice, and it may have the same machine from its own daemon.
func handleHistory(h *hub) http.HandlerFunc {
	byMachine := history.ByMachine(func(r *http.Request, query outbound.SeriesQuery) ([]history.Machine, error) {
		return h.usage.answer(workspaceOf(r), query, h.revoked)
	})
	return func(w http.ResponseWriter, r *http.Request) {
		if !history.AsksByMachine(r) {
			http.Error(w, "a relay answers for each machine: add by_machine=1", http.StatusBadRequest)
			return
		}
		// The names of every machine are not for a cache on a client's disk.
		w.Header().Set("Cache-Control", "no-store")
		byMachine(w, r)
	}
}

// crossOrigin lets a dashboard from another address read next, under the rule
// that the WebSocket has for it (originChecker). The same rule refuses every
// other page, before next runs. A request without an Origin is not from such a
// page.
func crossOrigin(h *hub, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		if origin := r.Header.Get("Origin"); origin != "" {
			if !h.upgrader.CheckOrigin(r) {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}
		if r.Method == http.MethodOptions {
			// The question a browser asks before it sends the token.
			w.Header().Set("Access-Control-Allow-Methods", http.MethodGet)
			w.Header().Set("Access-Control-Allow-Headers", "Authorization")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

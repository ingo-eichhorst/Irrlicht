// Package sessions provides HTTP handlers for session-scoped operations.
package sessions

import (
	"errors"
	"net/http"

	"irrlicht/core/adapters/outbound/httputil"
	services "irrlicht/core/application/services"
	"irrlicht/core/ports/outbound"
)

// focusRequester is the interface the focus handler calls into. Satisfied by
// *services.FocusService without importing the services package.
type focusRequester interface {
	RequestFocus(sessionID string) error
}

// NewFocusHandler returns an http.HandlerFunc that accepts
// POST /api/v1/sessions/{id}/focus and requests the given session's host
// terminal/IDE window to come to the foreground.
//
// Responses:
//   - 200: focus request broadcast (Swift app will activate the window)
//   - 400: malformed request (no session ID)
//   - 403: cross-origin browser request
//   - 404: session not found or has no launcher information
//   - 405: method not allowed
func NewFocusHandler(target focusRequester, log outbound.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// Same guard as the permission and activation handlers: the
		// dashboard's own origin and clients without the header pass.
		if httputil.IsCrossOriginBrowserRequest(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		sessionID := r.PathValue("id")
		if sessionID == "" {
			http.Error(w, "missing session id", http.StatusBadRequest)
			return
		}
		if err := target.RequestFocus(sessionID); err != nil {
			log.LogError("focus", sessionID, err.Error())
			switch {
			case errors.Is(err, services.ErrSessionNotFound):
				http.Error(w, err.Error(), http.StatusNotFound)
			case errors.Is(err, services.ErrNoLauncher):
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			default:
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}

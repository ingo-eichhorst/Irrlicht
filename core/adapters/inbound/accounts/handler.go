package accounts

import (
	"encoding/json"
	"net/http"

	"irrlicht/core/adapters/outbound/httputil"
	"irrlicht/core/domain/session"
)

// NotGranted is the body of the answer while the permission is missing.
const NotGranted = `not allowed: grant "Tell other programs how full your accounts are" in Irrlicht's permissions`

// NewHandler serves document on GET /api/v1/accounts while granted says yes,
// which it asks on every request. The route must be registered for this machine
// only.
func NewHandler(granted func() bool, document func() session.AccountsDocument) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if httputil.IsCrossOriginBrowserRequest(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if !granted() {
			http.Error(w, NotGranted, http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(document())
	}
}

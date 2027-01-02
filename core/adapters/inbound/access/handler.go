package access

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"

	"irrlicht/core/adapters/outbound/httputil"
	"irrlicht/core/domain/access"
	"irrlicht/core/ports/outbound"
)

// NotGranted is the body of the answer while the permission is missing.
const NotGranted = `not allowed: grant "Keep a record of what agents accessed" in Irrlicht's permissions`

// maxSessions is how many sessions one request can ask for.
const maxSessions = 500

// Recorder is what the handlers need of the record.
type Recorder interface {
	// Answer is the document for sessions. ok is false while it is not allowed.
	Answer(sessionIDs []string, names bool) (doc access.Document, ok bool)
	// Delete forgets a session with its subagents, or the sessions of a folder.
	Delete(sessionID, folder string) (records int, err error)
}

// NewGetHandler serves GET /api/v1/access?session=ID[&session=ID…][&names=1]. The
// route must be registered for this machine only.
func NewGetHandler(rec Recorder) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if httputil.IsCrossOriginBrowserRequest(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		query := r.URL.Query()
		sessions := query["session"]
		doc, ok := rec.Answer(sessions, query.Get("names") == "1")
		if !ok {
			http.Error(w, NotGranted, http.StatusForbidden)
			return
		}
		if len(sessions) == 0 || len(sessions) > maxSessions {
			http.Error(w, fmt.Sprintf("bad request: name 1 to %d sessions, each as session=ID", maxSessions), http.StatusBadRequest)
			return
		}
		writeJSON(w, doc)
	}
}

// NewDeleteHandler serves DELETE /api/v1/access?session=ID and ?folder=PATH. It
// needs no permission, because it can only make the record smaller. The route must
// be registered for this machine only.
func NewDeleteHandler(rec Recorder, log outbound.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if httputil.IsCrossOriginBrowserRequest(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		session, folder := r.URL.Query().Get("session"), r.URL.Query().Get("folder")
		if (session == "") == (folder == "") || folder != "" && !filepath.IsAbs(folder) {
			http.Error(w, "bad request: name either session=ID or folder=/full/path", http.StatusBadRequest)
			return
		}
		deleted, err := rec.Delete(session, folder)
		if err != nil {
			log.LogError("access", session, fmt.Sprintf("deleting the record failed: %v", err))
			http.Error(w, "the record was not deleted completely; see Irrlicht's log", http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]int{"deleted": deleted})
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

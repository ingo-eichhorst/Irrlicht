package main

import (
	"net/http"
	"strings"
	"time"
)

// requireToken wraps an HTTP API handler with the bearer-token gate. With auth
// off (store == nil) it is a pass-through, so existing no-auth deployments are
// unchanged. With auth on, the request must carry a valid token in either an
// `Authorization: Bearer <t>` header or a `?token=<t>` query param (the WS
// endpoint authenticates via the hello frame instead and is not wrapped). The
// token's identity (id + workspace) is attached to the request context so the
// handler reads only that tenant's sessions, and the push handlers key the
// subscription registry by the authenticated token.
func requireToken(store *authStore, next http.HandlerFunc) http.HandlerFunc {
	if store == nil {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r)
		id, workspace, ok := store.validate(token)
		if !ok {
			// The route pattern, not the URL: the query can carry ?token=.
			store.refusals.refused(remoteIP(r), r.Pattern, token != "", time.Now())
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r.WithContext(withIdentity(r.Context(), tokenIdentity{id: id, workspace: workspace})))
	}
}

// bearerToken extracts a token from an Authorization: Bearer header, falling
// back to the `token` query param (browsers can't set headers on some requests
// and the dashboard hydrates same-origin).
func bearerToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	}
	return r.URL.Query().Get("token")
}

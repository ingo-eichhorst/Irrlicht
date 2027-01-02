package main

import (
	"net/http"
	"time"

	"irrlicht/core/adapters/inbound/accounts"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
)

// registerAccountsRoute serves the limits of every account to programs on this
// machine, while the user's permission for it stands (#2374).
func registerAccountsRoute(mux *http.ServeMux, permService *services.PermissionService, usage *services.AccountUsageTracker) {
	mux.HandleFunc("GET /api/v1/accounts", localhostOnly(accounts.NewHandler(
		func() bool { return permService.Granted(accounts.Name, accounts.PermissionKey) },
		func() session.AccountsDocument { return session.BuildAccountsDocument(usage.Accounts(), time.Now()) },
	)))
}

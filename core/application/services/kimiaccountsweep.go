// kimiaccountsweep.go declares the Kimi Code plan quota (issue #2367) to the
// routed-account sweep: which hosts bind a session, which destination is polled for
// which host, and how the answer is read. The sweep and the poll are
// routedaccountsweep.go and routedaccountpoll.go.
package services

import (
	"context"
	"time"

	"irrlicht/core/adapters/outbound/kimiaccountapi"
	"irrlicht/core/domain/session"
)

// kimiAccount is Kimi's routed account. Its reading is quota windows and carries no
// Credits, so it names no billing arrangement. It names no check of a 200 body
// either: Kimi refuses a request without a key with a 401 (docs/providers/catalog.md,
// "Kimi (Kimi Code)").
var kimiAccount = routedAccount{
	key:          kimiaccountapi.KeyProvider,
	label:        "Kimi Code quota",
	logComponent: "kimiaccountsweep",
	read: func(ctx context.Context, p routedPoll) (routedReading, error) {
		snap, err := p.snapshot(ctx, routedDestination{
			// The key's own host, never a fixed one.
			key:   kimiaccountapi.DestinationKeyFor(p.cred.Host),
			auth:  kimiaccountapi.Auth(),
			build: buildKimiQuota,
		})
		return routedReading{snapshot: snap}, err
	},
}

// buildKimiQuota is the parser with its refusals marked, so that an answer it cannot
// read is named in the log even when the session was already in a failure streak.
func buildKimiQuota(body []byte, fetchedAt time.Time) (session.RateLimitSnapshot, error) {
	snap, err := kimiaccountapi.BuildSnapshot(body, fetchedAt)
	return snap, refusal(err)
}

// NewKimiAccountSweeper builds the sweep that binds the Kimi Code quota to every
// top-level session whose observed route names api.kimi.com or api.kimi.ai; Run
// starts it.
func NewKimiAccountSweeper(deps RoutedAccountSweeperDeps) *RoutedAccountSweeper {
	return newRoutedAccountSweeper(&kimiAccount, deps)
}

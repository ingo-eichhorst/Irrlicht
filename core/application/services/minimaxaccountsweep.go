// minimaxaccountsweep.go declares MiniMax's coding-plan quota (issue #2010) to
// the routed-account sweep: which hosts bind a session, which destination is
// polled for which host, what counts as a refusal, and how the response is
// read. The sweep and the poll are routedaccountsweep.go and
// routedaccountpoll.go.
package services

import (
	"context"
	"time"

	"irrlicht/core/adapters/outbound/minimaxaccountapi"
	"irrlicht/core/domain/session"
)

// minimaxAccount is MiniMax's routed account. Its reading is quota windows and
// carries no Credits, so it names no billing arrangement.
var minimaxAccount = routedAccount{
	key:          minimaxaccountapi.KeyProvider,
	label:        "MiniMax quota",
	logComponent: "minimaxaccountsweep",
	read: func(ctx context.Context, p routedPoll) (routedReading, error) {
		snap, err := p.snapshot(ctx, routedDestination{
			// The key's own region, never a fixed one: the two are separate
			// services, and a key must not reach the one it was not made for.
			key:   minimaxaccountapi.DestinationKeyFor(p.cred.Host),
			auth:  minimaxaccountapi.Auth(),
			build: buildMinimaxQuota,
			check: minimaxaccountapi.CheckBody,
		})
		return routedReading{snapshot: snap}, err
	},
}

// buildMinimaxQuota is the parser with its refusals marked, so that a response
// it cannot read is named in the log even when the session was already in a
// failure streak.
func buildMinimaxQuota(body []byte, fetchedAt time.Time) (session.RateLimitSnapshot, error) {
	snap, err := minimaxaccountapi.BuildSnapshot(body, fetchedAt)
	return snap, refusal(err)
}

// NewMinimaxAccountSweeper builds the sweep that binds the MiniMax quota to
// every top-level session whose observed route names api.minimax.io or
// api.minimax.cn; Run starts it.
func NewMinimaxAccountSweeper(deps RoutedAccountSweeperDeps) *RoutedAccountSweeper {
	return newRoutedAccountSweeper(&minimaxAccount, deps)
}

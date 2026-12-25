// zaiaccountsweep.go declares Z.ai's GLM Coding Plan quota (issue #2010) to
// the routed-account sweep: which host binds a session, which destination is
// polled, and how its response is read. The sweep and the poll are
// routedaccountsweep.go and routedaccountpoll.go.
package services

import (
	"context"

	"irrlicht/core/adapters/outbound/zaiaccountapi"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// zaiAccount is Z.ai's routed account. Its reading is quota windows and
// carries no Credits, so it names no billing arrangement.
var zaiAccount = routedAccount{
	key:          zaiaccountapi.KeyProvider,
	label:        "Z.ai quota",
	logComponent: "zaiaccountsweep",
	read: func(ctx context.Context, p routedPoll) (routedReading, error) {
		snap, err := p.snapshot(ctx, routedDestination{
			key:   zaiaccountapi.DestinationKey,
			auth:  zaiaccountapi.Auth(),
			build: zaiaccountapi.BuildSnapshot,
		})
		return routedReading{snapshot: snap}, err
	},
}

// ZaiCredentialReader, ZaiAccountSweeperDeps and ZaiAccountSweeper are the
// routed-account types under the names the Z.ai integration had first.
type (
	ZaiCredentialReader   = RoutedCredentialReader
	ZaiAccountSweeperDeps = RoutedAccountSweeperDeps
	ZaiAccountSweeper     = RoutedAccountSweeper
)

// NewZaiAccountSweeper builds the sweep that binds the Z.ai quota to every
// top-level session whose observed route names api.z.ai; Run starts it.
func NewZaiAccountSweeper(deps ZaiAccountSweeperDeps) *ZaiAccountSweeper {
	return newRoutedAccountSweeper(&zaiAccount, deps)
}

// ZaiAccountRefresh is one Z.ai poll under cred, outside the sweep. Only
// tests call it: the sweep runs the same zaiAccount.read through
// RoutedAccountSweeper.reading. See routedPoll.snapshot for what a failure
// returns.
func ZaiAccountRefresh(
	ctx context.Context,
	poller *AccountPoller,
	transport outbound.AccountQuotaTransport,
	granted func() bool,
	sessionID string,
	cred zaiaccountapi.Credential,
) (*session.RateLimitSnapshot, error) {
	r, err := zaiAccount.read(ctx, routedPoll{
		account: &zaiAccount, poller: poller, transport: transport,
		granted: granted, sessionID: sessionID, cred: cred,
	})
	return r.snapshot, err
}

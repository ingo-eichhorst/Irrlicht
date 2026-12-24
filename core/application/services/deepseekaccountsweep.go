// deepseekaccountsweep.go declares DeepSeek's prepaid balance (issue #2009)
// to the routed-account sweep: which host binds a session, which destination
// is polled, how its response is read, and why a balance read with a
// session's key describes what that session spends. The sweep and the poll
// are routedaccountsweep.go and routedaccountpoll.go.
package services

import (
	"context"
	"time"

	"irrlicht/core/adapters/outbound/deepseekaccountapi"
	"irrlicht/core/domain/session"
)

// deepSeekAccount is DeepSeek's routed account.
//
// The arrangement is a constant, not something read from the response,
// because DeepSeek documents one way to pay for its API. Its pricing page
// says "The corresponding fees will be directly deducted from your topped-up
// balance or granted balance" and names no subscription
// (https://api-docs.deepseek.com/quick_start/pricing, read 2026-12-25), the
// balance endpoint reports exactly those two components, and
// api.deepseek.com is DeepSeek's own host, not a gateway that could forward
// to another biller. So a session observed on that host, sending the key in
// that route's settings file, spends that key's balance: provider-credits. A
// gateway such as OpenRouter, where one host also serves "bring your own
// key", has to establish its arrangement from a response instead.
var deepSeekAccount = routedAccount{
	key:          deepseekaccountapi.KeyProvider,
	label:        "DeepSeek balance",
	logComponent: "deepseekaccountsweep",
	read: func(ctx context.Context, p routedPoll) (routedReading, error) {
		snap, err := p.snapshot(ctx, routedDestination{
			key:   deepseekaccountapi.DestinationKey,
			auth:  deepseekaccountapi.Auth(),
			build: buildDeepSeekBalance,
		})
		return routedReading{snapshot: snap, arrangement: session.BillingArrangementProviderCredits}, err
	},
}

// buildDeepSeekBalance is the parser with its refusals marked, so that a
// balance held in two currencies is named in the log even when the session
// was already in a failure streak.
func buildDeepSeekBalance(body []byte, fetchedAt time.Time) (session.RateLimitSnapshot, error) {
	snap, err := deepseekaccountapi.BuildSnapshot(body, fetchedAt)
	return snap, refusal(err)
}

// NewDeepSeekAccountSweeper builds the sweep that binds the DeepSeek balance
// to every top-level session whose observed route names api.deepseek.com;
// Run starts it.
func NewDeepSeekAccountSweeper(deps RoutedAccountSweeperDeps) *RoutedAccountSweeper {
	return newRoutedAccountSweeper(&deepSeekAccount, deps)
}

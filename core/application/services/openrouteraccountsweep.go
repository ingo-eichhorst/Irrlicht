// openrouteraccountsweep.go declares OpenRouter's prepaid credits (issue
// #2009) to the routed-account sweep. Unlike DeepSeek's it takes two
// destinations and an arrangement read from a response: /key says whose
// account pays for the key's requests and what the key itself may still
// spend, /credits what the account has left. How their outcomes combine is
// the table in testdata/openrouter_combinations.json, which
// TestOpenRouterAccountSweep_Combinations runs row by row.
package services

import (
	"context"
	"errors"
	"fmt"

	"irrlicht/core/adapters/outbound/openrouteraccountapi"
)

// openRouterAccount is OpenRouter's routed account.
var openRouterAccount = routedAccount{
	key:          openrouteraccountapi.KeyProvider,
	label:        "OpenRouter balance",
	logComponent: "openrouteraccountsweep",
	read:         readOpenRouter,
}

// NewOpenRouterAccountSweeper builds the sweep that binds an OpenRouter
// reading to every top-level session whose observed route names
// openrouter.ai; Run starts it.
func NewOpenRouterAccountSweeper(deps RoutedAccountSweeperDeps) *RoutedAccountSweeper {
	return newRoutedAccountSweeper(&openRouterAccount, deps)
}

// errOpenRouterNoAmount is logged for the "unknown" reading.
var errOpenRouterNoAmount = errors.New("services: OpenRouter does not give this key its account's credits, and reports no remaining limit or budget for the key, so no amount is known")

// failureUnreadableCredits is the RetrievalFailure of a reading whose
// /credits answer arrived and could not be read. The other values are
// outbound.QuotaFailureReason's.
const failureUnreadableCredits = "unreadable_response"

// readOpenRouter shows the tightest bound that is known: the key's own limit
// and the budget that blocks it first from /key, the account's credits from
// /credits. The reading is named after the bound it shows and carries the
// time that bound was observed at.
//
// /key alone decides the arrangement, so without an answer from it, now or
// earlier, there is no reading.
//
// /credits refusing a key that /key accepts is that key's normal state and not
// a failure: OpenRouter documents a 403 there for some keys. The credits are
// then not known, an earlier value included, until /credits answers again,
// and the reading carries no failure for them and logs nothing. A refusal
// that came with /key's own is the key being revoked. It says nothing about
// the credits, whose earlier value stays, marked, as /key's does.
//
// Any other /credits failure could hide a tighter bound, so it marks the
// reading (RetrievalFailure) whichever bound is shown. With no other bound
// known there is no reading: "unknown" says that OpenRouter does not give the
// amount, and only the refusal says that.
func readOpenRouter(ctx context.Context, p routedPoll) (routedReading, error) {
	keyObs, keyErr := p.observe(ctx, routedDestination{key: openrouteraccountapi.KeyDestinationKey, auth: openrouteraccountapi.Auth()})
	// Polled whatever /key answered: the sweep forgets a poll key it did not
	// use, and with it the cached value and the backoff.
	creditsObs, creditsErr := p.observe(ctx, routedDestination{key: openrouteraccountapi.CreditsDestinationKey, auth: openrouteraccountapi.Auth()})
	if !keyObs.HasValue {
		return routedReading{}, fmt.Errorf("/key: %w", keyErr)
	}
	key, err := openrouteraccountapi.ParseKey(keyObs.Body)
	if err != nil {
		return routedReading{}, refusal(err)
	}

	var reading routedReading
	reading.arrangement, reading.notCovered = key.Arrangement()

	bounds := key.Bounds
	creditsFailure := creditsObs.FailureReason
	switch {
	case creditsRefused(creditsObs, keyObs):
		creditsFailure = ""
	case creditsObs.HasValue:
		credits, err := openrouteraccountapi.ParseCredits(creditsObs.Body)
		if err != nil {
			creditsFailure, creditsErr = failureUnreadableCredits, refusal(err)
			break
		}
		bounds = append(bounds, credits)
	case creditsFailure == "":
		// Never asked: the permission went away after /key answered.
		return routedReading{}, fmt.Errorf("/credits: %w", creditsErr)
	}
	// Without an arrangement the snapshot goes on to session.BalanceCovers,
	// which refuses it: that reason matters more than this failure.
	if len(bounds) == 0 && creditsFailure != "" && reading.arrangement != "" {
		return routedReading{}, fmt.Errorf("/credits: %w", creditsErr)
	}

	bound, known := openrouteraccountapi.Tightest(bounds)
	shown := keyObs
	if known && bound.Product == openrouteraccountapi.ProductCredits {
		shown = creditsObs
	}
	snap := openrouteraccountapi.BuildSnapshot(bound, known, shown.FetchedAt)
	// The key both bodies were fetched with. Two different ones would let one
	// key's arrangement vouch for another key's money, so they name none.
	snap.QuotaID = keyObs.CredentialRef
	if creditsObs.HasValue && creditsObs.CredentialRef != keyObs.CredentialRef {
		snap.QuotaID = ""
	}

	reading.snapshot = &snap
	// The error is what the sweep logs, once per streak. It stays non-nil
	// while the poller backs off and its own error is nil, because the sweep
	// takes nil for the end of the streak.
	switch {
	case keyObs.Stale:
		snap.RetrievalFailure, snap.LastAttemptAt = keyObs.FailureReason, keyObs.LastAttempt.Unix()
		return reading, openRouterFailure("/key", keyObs.FailureReason, keyErr)
	case creditsFailure != "":
		snap.RetrievalFailure, snap.LastAttemptAt = creditsFailure, creditsObs.LastAttempt.Unix()
		return reading, openRouterFailure("/credits", creditsFailure, creditsErr)
	case !known:
		return reading, refusal(errOpenRouterNoAmount)
	}
	return reading, nil
}

// creditsRefused reports whether /credits refuses a key that /key accepts: it
// has refused it since its last success, and /key either has not or began to
// later. Within one sweep /key is asked first, so a key revoked since the last
// sweep is refused by /key at the same time or earlier.
func creditsRefused(credits, key Observation) bool {
	return !credits.RefusedAt.IsZero() && (key.RefusedAt.IsZero() || credits.RefusedAt.Before(key.RefusedAt))
}

func openRouterFailure(path, reason string, err error) error {
	if err == nil {
		err = errors.New(reason)
	}
	return fmt.Errorf("%s: %w", path, err)
}

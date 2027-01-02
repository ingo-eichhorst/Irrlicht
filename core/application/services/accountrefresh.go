package services

import (
	"context"
	"errors"
	"fmt"
	"time"

	"irrlicht/core/domain/session"
)

// QuotaRecorder keeps a quota reading for the history of its subscription
// (issue #2378). It decides what is new: it gets the same reading many times.
type QuotaRecorder func(*session.RateLimitSnapshot)

// record hands snap to r, when there are both.
func (r QuotaRecorder) record(snap *session.RateLimitSnapshot) {
	if r != nil && snap != nil {
		r(snap)
	}
}

// snapshot finishes an account-quota refresh once obs holds
// a value: build parses the body, SampledAt and LastSuccessAt are the
// observation's own FetchedAt (build stamps them from it), LastAttemptAt is
// the poller's last attempt, and a stale observation — a failure after an
// earlier success — returns that reading stamped with RetrievalFailure
// alongside a non-nil error, so a caller can keep showing it without it
// passing for current (issue #2057). err is the Poll error, if any. what
// names the quota in error text. Shared by MuseAccountRefresh,
// MistralVibeRefresh, routedPoll.snapshot and refreshPlan, each of which has its own no-value branch.
//
// A reading that is not stale goes to the quota recorder, also an unchanged one:
// the sweeps drop that before it reaches a session.
func (p *AccountPoller) snapshot(obs Observation, err error, what string,
	build func([]byte, time.Time) (session.RateLimitSnapshot, error)) (*session.RateLimitSnapshot, error) {
	snap, perr := build(obs.Body, obs.FetchedAt)
	if perr != nil {
		return nil, fmt.Errorf("services: parsing %s: %w", what, perr)
	}
	if !obs.LastAttempt.IsZero() {
		snap.LastAttemptAt = obs.LastAttempt.Unix()
	}
	if obs.Stale {
		snap.RetrievalFailure = obs.FailureReason
		if err == nil {
			err = fmt.Errorf("services: %s is stale: %s", what, obs.FailureReason)
		} else {
			err = fmt.Errorf("services: polling %s (serving the last reading): %w", what, err)
		}
		return &snap, err
	}
	p.recordQuota.record(&snap)
	return &snap, nil
}

// refreshPlan polls req, or serves the cached answer, and has build read it. what
// names the plan in error text. Shared by the plans that are read through the one
// login a command-line tool has: Copilot's and Antigravity's.
//
// With nothing to serve it returns (nil, err), never a zero reading. An answer
// that build refuses is such an error, marked errResponseRefused. A poll that
// fails after an earlier success returns that reading with RetrievalFailure set,
// beside the error.
func refreshPlan(ctx context.Context, poller *AccountPoller, req PollRequest, what string,
	build func([]byte, time.Time) (session.RateLimitSnapshot, error)) (*session.RateLimitSnapshot, error) {
	obs, err := poller.Poll(ctx, req)
	// A revoke during the poll hands back the reading the poller held
	// (AccountPoller.notPublished). A revoked refresh returns nothing.
	if !req.Granted() {
		return nil, errors.New("services: " + what + ": the permission is not granted")
	}
	if !obs.HasValue {
		switch {
		case err != nil:
			return nil, fmt.Errorf("services: polling %s: %w", what, err)
		case obs.FailureReason != "":
			return nil, fmt.Errorf("services: %s is not available: %s", what, obs.FailureReason)
		default:
			return nil, errors.New("services: " + what + " is not available yet")
		}
	}
	return poller.snapshot(obs, err, what, func(body []byte, fetchedAt time.Time) (session.RateLimitSnapshot, error) {
		snap, err := build(body, fetchedAt)
		return snap, refusal(err)
	})
}

package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/museaccountapi"
	"irrlicht/core/application/services"
	"irrlicht/core/ports/outbound"
)

// Issue #2057 review: the defect #2057 fixed was "no production caller", so
// the builder that hands the daemon its sweep is pinned here. It does not
// reach startBackgroundLoops' `go ...Run` line; that start is covered only by
// the live check named in the PR.
func TestMuseAccountAPI_SweeperIsBuiltWhenTheTransportIs(t *testing.T) {
	api := museAccountAPIEffects(e2eLog{}, services.NewAccountPoller())
	if api.transport == nil {
		t.Fatal("museAccountAPIEffects built no transport for the fixed Muse destination")
	}
	if api.sweeper(nil, nil, nil, e2eLog{}) == nil {
		t.Fatal("sweeper() returned nil with a transport; the daemon would start no sweep")
	}
}

func TestMuseAccountAPI_NoSweeperWithoutATransport(t *testing.T) {
	if got := (museAccountAPI{}).sweeper(nil, nil, nil, e2eLog{}); got != nil {
		t.Fatal("sweeper() built a sweep with no transport to poll through")
	}
}

// countingCredentials counts the reads the wiring makes; each one is a macOS
// Keychain dialog on Muse's Keychain route (issue #2062).
type countingCredentials struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (c *countingCredentials) Resolve(context.Context) (outbound.Credential, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.err != nil {
		return outbound.Credential{}, c.err
	}
	return outbound.NewCredential("tok"), nil
}

func (c *countingCredentials) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// waitForReads polls until c has made want reads, failing at a deadline.
func waitForReads(t *testing.T, c *countingCredentials, want int) {
	t.Helper()
	if !pollUntil(t, 5*time.Second, 5*time.Millisecond, func() bool { return c.count() >= want }) {
		t.Fatalf("after 5s: %d credential reads, want %d", c.count(), want)
	}
}

// Issue #2062: a grant (Start) reads the credential once, and every resolve
// the sweep then makes is served from that read; a revoke (Stop) drops it, so
// the next grant reads it again.
func TestMuseAccountAPI_ReadsCredentialOncePerGrant(t *testing.T) {
	creds := &countingCredentials{}
	api := newMuseAccountAPI(e2eLog{}, services.NewAccountPoller(), creds)
	mustRun(t, api.Start)
	waitForReads(t, creds, 1)
	for i := 0; i < 5; i++ {
		mustResolve(t, api)
	}
	if n := creds.count(); n != 1 {
		t.Fatalf("credential read %d times after one grant and five resolves, want 1", n)
	}

	mustRun(t, api.Stop)
	mustRun(t, api.Start)
	waitForReads(t, creds, 2)
	mustResolve(t, api)
	if n := creds.count(); n != 2 {
		t.Fatalf("credential read %d times after a revoke and a re-grant, want 2", n)
	}
}

func mustRun(t *testing.T, effect func() error) {
	t.Helper()
	if err := effect(); err != nil {
		t.Fatal(err)
	}
}

func mustResolve(t *testing.T, api museAccountAPI) {
	t.Helper()
	if _, err := api.resolver.Resolve(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Issue #2062: a failed Keychain read is not retried by later resolves, so
// an unanswered dialog is not raised again until the permission is revoked
// and granted again.
func TestMuseAccountAPI_FailedReadIsStickyUntilRegrant(t *testing.T) {
	creds := &countingCredentials{err: fmt.Errorf("%w: lookup: security did not answer", museaccountapi.ErrKeychainRead)}
	api := newMuseAccountAPI(e2eLog{}, services.NewAccountPoller(), creds)
	if err := api.Start(); err != nil {
		t.Fatal(err)
	}
	waitForReads(t, creds, 1)
	for i := 0; i < 5; i++ {
		if _, err := api.resolver.Resolve(context.Background()); err == nil {
			t.Fatalf("resolve %d succeeded; want the cached failure", i)
		}
	}
	if n := creds.count(); n != 1 {
		t.Fatalf("credential read %d times after a failed read, want 1", n)
	}
	if err := api.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := api.Start(); err != nil {
		t.Fatal(err)
	}
	waitForReads(t, creds, 2)
}

// Issue #2062 review: a failure that raised no dialog — Muse not logged in
// yet when the permission was granted — is read again on the next resolve,
// so a later `muse login` is picked up without a revoke and re-grant.
// tools/lib/muse-account-sweep-mutations_test.sh makes the daemon's predicate
// keep every failure.
func TestMuseAccountAPI_FailureWithoutADialogIsRetried(t *testing.T) {
	assertFailureWithoutADialogIsRetried(t, errors.New("museaccountapi: reading auth.json: no such file"))
}

// Issue #2261: the same, with the cache held between the end of Start's read
// and the drop of its failure (slowMatchError), the half of the window the CI
// failure "credential read 1 times, want 4" came from.
// tools/lib/muse-account-sweep-mutations_test.sh puts back the wait #2261
// replaced, and the single settling resolve its triage proposed, and requires
// this test to go red under each.
func TestMuseAccountAPI_FailureWithoutADialogIsRetriedPastASlowDrop(t *testing.T) {
	assertFailureWithoutADialogIsRetried(t, slowMatchError{})
}

func assertFailureWithoutADialogIsRetried(t *testing.T, failure error) {
	t.Helper()
	creds := &countingCredentials{err: failure}
	api := newMuseAccountAPI(e2eLog{}, services.NewAccountPoller(), creds)
	if err := api.Start(); err != nil {
		t.Fatal(err)
	}
	waitForReads(t, creds, 1)
	settleOnOwnRead(t, api, creds)

	base := creds.count()
	for i := 0; i < 3; i++ {
		_, _ = api.resolver.Resolve(context.Background())
	}
	if n := creds.count(); n != base+3 {
		t.Fatalf("credential read %d times for three resolves after %d, want %d: a failure with no dialog was kept", n, base, base+3)
	}
}

// settleOnOwnRead waits until Start's read is over in the cache too, not only
// in the counter (issue #2261). The counter moves inside the inner read,
// before the cache has dropped Start's failure, and a resolve landing before
// that drop is served Start's read instead of reading: it joins the read while
// it runs, or gets its failure straight away once it is done. Returning from a
// resolve settles nothing either, as a joining resolve returns when the read
// is done, still ahead of the drop. A resolve that ran the read itself has
// dropped it before returning (GrantCredentialCache.Resolve), so this resolves
// until the counter moves during one of its own resolves.
func settleOnOwnRead(t *testing.T, api museAccountAPI, creds *countingCredentials) {
	t.Helper()
	start := time.Now()
	if !pollUntil(t, 5*time.Second, 5*time.Millisecond, func() bool {
		before := creds.count()
		_, _ = api.resolver.Resolve(context.Background())
		return creds.count() > before
	}) {
		t.Fatalf("after %v no resolve read the credential again (%d reads): a failure with no dialog was kept",
			time.Since(start).Round(time.Millisecond), creds.count())
	}
}

// slowMatchError is a failure that raised no dialog and is slow to tell so.
// The daemon's keep-failure predicate matches it with errors.Is, which calls
// Is, and GrantCredentialCache.Resolve runs that predicate after the read's
// close(r.done) and before drop(r). The sleep only holds that window open:
// nothing in the test waits on it.
type slowMatchError struct{}

func (slowMatchError) Error() string { return "museaccountapi: reading auth.json: no such file" }

func (slowMatchError) Is(error) bool {
	time.Sleep(50 * time.Millisecond)
	return false
}

// Issue #2062: a revoke (Stop) drops the cached credential by itself, without
// waiting for a later grant to replace it.
// tools/lib/muse-account-sweep-mutations_test.sh removes Stop's reset.
func TestMuseAccountAPI_RevokeDropsTheCredential(t *testing.T) {
	creds := &countingCredentials{}
	api := newMuseAccountAPI(e2eLog{}, services.NewAccountPoller(), creds)
	if err := api.Start(); err != nil {
		t.Fatal(err)
	}
	waitForReads(t, creds, 1)
	if err := api.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := api.resolver.Resolve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := creds.count(); n != 2 {
		t.Fatalf("credential read %d times, want 2: a resolve after a revoke was served the credential cached before it", n)
	}
}

// Issue #2062: Apply (Start) resets the cache itself rather than relying on a
// Remove before it, so an Apply re-run while already granted — the #1362
// retry path — reads the credential again.
// tools/lib/muse-account-sweep-mutations_test.sh removes Start's reset.
func TestMuseAccountAPI_ApplyRereadsTheCredential(t *testing.T) {
	creds := &countingCredentials{}
	api := newMuseAccountAPI(e2eLog{}, services.NewAccountPoller(), creds)
	if err := api.Start(); err != nil {
		t.Fatal(err)
	}
	waitForReads(t, creds, 1)
	if err := api.Start(); err != nil {
		t.Fatal(err)
	}
	waitForReads(t, creds, 2)
}

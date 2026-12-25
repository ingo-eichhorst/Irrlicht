package services

import (
	"context"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/deepseekaccountapi"
	"irrlicht/core/domain/session"
)

// Target of D3a and D3b: the balance is compared with the session's key by
// the key its body was FETCHED with. The poller's entry for key A is filled
// here with a body fetched with key B, which is what any future sharing
// defect in the poll key would amount to, and the session on key A must then
// show nothing.
func TestRoutedAccountSweep_BalanceFetchedWithAnotherKeyIsNeverAttached(t *testing.T) {
	r := newDeepSeekRig(t)
	r.answer = answerPerKey(map[string]string{"key-a": cnyBalance("7.00"), "key-b": cnyBalance("42.00")})
	r.add("a", "key-a")
	if _, err := r.poller.Poll(context.Background(), PollRequest{
		Key:      routedAccountQuotaKey(session.ProviderDeepSeek, deepseekaccountapi.DestinationKey, rigCredential("key-a").Fingerprint),
		Granted:  alwaysGranted,
		Resolver: resolvedCredential{cred: rigCredential("key-b")}, Transport: r,
	}); err != nil {
		t.Fatal(err)
	}

	r.tick(0)

	if len(r.fetches) != 1 || r.fetches[0] != "key-b" {
		t.Fatalf("setup: requests = %v, want only the one with key-b", r.fetches)
	}
	if got := r.reading("a"); got != nil {
		t.Fatalf("the balance of another key was attached to this session: %+v", got)
	}
	if len(r.log.info) != 1 {
		t.Errorf("log = %q, want one line saying why there is no balance", r.log.info)
	}
}

// A provider's reading names the billing arrangement of the key. A balance
// under any arrangement but the provider's own credits is not attached: BYOK
// spends another account's money, and an arrangement nobody established is
// not assumed.
func TestRoutedAccountSweep_AttachesOnlyTheProvidersOwnCredits(t *testing.T) {
	for arrangement, attached := range map[string]bool{
		session.BillingArrangementProviderCredits: true,
		session.BillingArrangementBYOK:            false,
		"":                                        false,
	} {
		account := deepSeekAccount
		account.read = func(ctx context.Context, p routedPoll) (routedReading, error) {
			reading, err := deepSeekAccount.read(ctx, p)
			reading.arrangement = arrangement
			return reading, err
		}
		r := newBalanceRig(t, func(deps RoutedAccountSweeperDeps) *RoutedAccountSweeper {
			return newRoutedAccountSweeper(&account, deps)
		})
		r.answer = alwaysAnswer(cnyBalance("7.00"))
		r.add("a", "k")

		r.tick(0)

		if got := r.reading("a") != nil; got != attached {
			t.Errorf("arrangement %q: balance attached = %v, want %v", arrangement, got, attached)
		}
	}
}

// Target of O16 in tools/lib/openrouter-balance-mutations_test.sh. A
// permission that goes away while a request runs takes an earlier balance
// with it in the same sweep, also one that is only held because the last poll
// failed.
func TestRoutedAccountSweep_RevokeDuringTheRequestShowsNoStaleBalance(t *testing.T) {
	r := newDeepSeekRig(t)
	r.add("a", "k")
	r.answer = alwaysAnswer(cnyBalance("5.00"))
	r.tick(0)
	r.answer = networkDown
	r.tick(6 * time.Minute)
	if snap := r.requireBalance("a", 5); snap.RetrievalFailure == "" {
		t.Fatal("setup: the balance is not marked stale after the failed poll")
	}
	revoked := false
	r.granted = func() bool { return !revoked }
	r.answer = func(string) (string, error) {
		revoked = true
		return cnyBalance("4.00"), nil
	}

	r.tick(time.Minute)

	if !revoked {
		t.Fatal("setup: no request was running when the permission went away")
	}
	if got := r.reading("a"); got != nil {
		t.Fatalf("a balance of %v is still shown after the permission went away", got.Credits.Balance)
	}
}

// CredentialRef belongs to the body: it is the key that fetched it, not the
// key of whoever asks for the cached reading.
func TestAccountPoller_ObservationNamesTheCredentialThatFetchedIt(t *testing.T) {
	r := newDeepSeekRig(t)
	r.answer = alwaysAnswer(cnyBalance("7.00"))
	poll := func(key string) Observation {
		t.Helper()
		obs, err := r.poller.Poll(context.Background(), PollRequest{
			Key:     AccountQuotaKey{Provider: "p", Account: "shared", Scope: "s"},
			Granted: alwaysGranted, Resolver: resolvedCredential{cred: rigCredential(key)}, Transport: r,
		})
		if err != nil {
			t.Fatal(err)
		}
		return obs
	}
	want := rigCredential("key-a").Ref()
	if got := poll("key-a").CredentialRef; got != want {
		t.Fatalf("CredentialRef = %q after key-a fetched, want %q", got, want)
	}
	if got := poll("key-b").CredentialRef; got != want {
		t.Errorf("CredentialRef = %q when key-b reads key-a's cached reading, want %q", got, want)
	}
}

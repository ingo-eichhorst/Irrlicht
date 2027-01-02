package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/zaiaccountapi"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// Issue #2378: every fresh answer of an account API goes to the quota log. A
// sweep does not write an unchanged answer to its sessions, so the poller is
// the only place that sees one; and an answer that is only repeated because the
// next poll failed must not pass for a new look.
func TestAccountPoller_HandsFreshReadingsToTheRecorder(t *testing.T) {
	zai := bodyPerKey(map[string]string{"k": "7"}).fn
	for name, tc := range map[string]struct {
		answer  func(int, outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error)
		refresh func(*AccountPoller, *fakeTransport) (*session.RateLimitSnapshot, error)
	}{
		"muse": {museFixtureTransport().fn, func(p *AccountPoller, tr *fakeTransport) (*session.RateLimitSnapshot, error) {
			return MuseAccountRefresh(context.Background(), p, fakeResolver{secret: "s"}, tr, alwaysGranted, "s1")
		}},
		"vibe": {vibeTransport(func(int) error { return nil }).fn, func(p *AccountPoller, tr *fakeTransport) (*session.RateLimitSnapshot, error) {
			return refreshVibe(p, &fakeBrowserSession{account: "chrome-profile:/p/Default"}, tr, alwaysGranted)
		}},
		"copilot": {func(int, outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
			return outbound.AccountQuotaResponse{StatusCode: 200, Body: []byte(freePlan(t))}, nil
		}, func(p *AccountPoller, tr *fakeTransport) (*session.RateLimitSnapshot, error) {
			w := &fakeRateLimitWriter{}
			NewCopilotAccountSweeper(CopilotAccountSweeperDeps{
				Sessions: staticSessions{copilotSession("s1", session.BillingArrangementPlanAllowance)}, Writer: w, Poller: p,
				Resolver: &countingResolver{}, Transport: tr, Granted: alwaysGranted, Grants: func() int64 { return 1 },
				Adapter: "copilot", Log: &sweepLogger{}, Interval: time.Minute,
			}).RunOnce(context.Background())
			if writes := w.snapshot(); len(writes) == 1 {
				return writes[0].snap, nil
			}
			return nil, errors.New("the sweep wrote no reading")
		}},
		"a routed key": {zai, func(p *AccountPoller, tr *fakeTransport) (*session.RateLimitSnapshot, error) {
			return ZaiAccountRefresh(context.Background(), p, tr, alwaysGranted, "s1", zaiaccountapi.Credential{Key: outbound.NewCredential("k"), Fingerprint: "fp"})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 12, 25, 11, 38, 0, 0, time.UTC)
			start, fail := now, false
			tr := &fakeTransport{fn: func(n int, req outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
				if fail {
					return outbound.AccountQuotaResponse{}, authRejected()
				}
				return tc.answer(n, req)
			}}
			p := NewAccountPoller()
			p.now = func() time.Time { return now }
			var at []int64
			p.SetQuotaRecorder(func(s *session.RateLimitSnapshot) {
				if len(s.Windows) == 0 || s.RetrievalFailure != "" {
					t.Errorf("recorded %+v, want a fresh reading with a window", *s)
				}
				at = append(at, s.SampledAt-start.Unix())
			})

			next := int64((pollFreshWindow + time.Second) / time.Second)
			for range 2 { // the same answer twice
				if _, err := tc.refresh(p, tr); err != nil {
					t.Fatal(err)
				}
				now = now.Add(pollFreshWindow + time.Second)
			}
			if len(at) != 2 || at[0] != 0 || at[1] != next {
				t.Fatalf("recorded readings %v seconds after the first poll, want [0 %d]", at, next)
			}
			fail = true
			if snap, _ := tc.refresh(p, tr); snap == nil || snap.RetrievalFailure == "" {
				t.Fatalf("setup: after the failed poll the reading is %+v, want the last one, marked", snap)
			}
			if len(at) != 2 {
				t.Errorf("a failed poll recorded a reading: %v", at)
			}
		})
	}
}

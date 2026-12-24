package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// fixedBodyTransport answers every fetch with one body and counts the fetches.
type fixedBodyTransport struct {
	body  string
	calls atomic.Int32
}

func (f *fixedBodyTransport) Fetch(context.Context, outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
	f.calls.Add(1)
	return outbound.AccountQuotaResponse{StatusCode: 200, Body: []byte(f.body)}, nil
}

// oneSession lists one session that shows no reading, and ends the sweep it
// was listed for as soon as a reading is written to it.
type oneSession struct {
	st    *session.SessionState
	wrote func()
}

func (o oneSession) ListAll() ([]*session.SessionState, error) {
	return []*session.SessionState{o.st}, nil
}

func (o oneSession) SetProviderRateLimit(string, string, *session.RateLimitSnapshot) bool {
	o.wrote()
	return true
}

// TestRoutedAccountAPI_StopRevokesItsOwnProviderOnly drives both routed
// providers over the one shared poller, through the effects the consent
// catalog is built from: turning one row off drops that provider's cached
// reading at once and leaves the other's alone. A row wired to the wrong
// provider's effects, or a provider whose Stop, reader and sweep name
// different billing providers, fails here.
func TestRoutedAccountAPI_StopRevokesItsOwnProviderOnly(t *testing.T) {
	const zai, deepSeek = "zai", "deepseek"
	for _, stopped := range []string{zai, deepSeek} {
		t.Run(stopped, func(t *testing.T) {
			poller := services.NewAccountPoller()
			transports := map[string]*fixedBodyTransport{
				zai: {body: `{"code":200,"success":true,"data":{"level":"lite","limits":[` +
					`{"type":"CREDIT_LIMIT","unit":3,"number":5,"usage":2000,"currentValue":2,"remaining":1997,"percentage":1,"nextResetTime":1795284966038}]}}`},
				deepSeek: {body: `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"1.00","granted_balance":"0.00","topped_up_balance":"1.00"}]}`},
			}
			apis := map[string]routedAccountAPI{}
			for name, provider := range map[string]routedAccountProvider{zai: zaiAccountProvider, deepSeek: deepSeekAccountProvider} {
				reader, err := provider.newReader(func(string, map[string]struct{}) (map[string]string, error) {
					return map[string]string{"ANTHROPIC_BASE_URL": "https://" + provider.key.Host + "/anthropic", "ANTHROPIC_AUTH_TOKEN": "k-" + name}, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				apis[name] = newRoutedAccountAPI(provider, poller, transports[name], reader)
			}
			sweepBoth := func() {
				t.Helper()
				for name, api := range apis {
					sweepOnce(t, name, api)
				}
			}

			sweepBoth()
			sweepBoth()
			for name, tr := range transports {
				if got := tr.calls.Load(); got != 1 {
					t.Fatalf("%s: fetches = %d before the revoke, want 1 (the second sweep reads the cache)", name, got)
				}
			}

			effects := accountQuotaConsentEffects(museAccountAPI{}, apis[zai], apis[deepSeek], mistralVibeAPI{})
			stop := map[string]func() error{zai: effects.StopZaiAccountAPI, deepSeek: effects.StopDeepSeekAccountAPI}[stopped]
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			sweepBoth()
			for name, tr := range transports {
				want := int32(1)
				if name == stopped {
					want = 2
				}
				if got := tr.calls.Load(); got != want {
					t.Errorf("after revoking %s, %s: fetches = %d, want %d", stopped, name, got, want)
				}
			}
		})
	}
}

// sweepOnce runs api's own sweep over one session routed to its provider
// until the reading is written.
func sweepOnce(t *testing.T, name string, api routedAccountAPI) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	written := false
	one := oneSession{
		st: &session.SessionState{SessionID: name, Route: &session.RouteObservation{
			Status: session.RouteObserved, Endpoint: "https://" + api.provider.key.Host + "/anthropic", SettingsFile: "settings.json"}},
		wrote: func() { written = true; cancel() },
	}
	api.provider.newSweeper(services.RoutedAccountSweeperDeps{
		Sessions: one, Writer: one, Poller: api.poller, Credentials: api.credentials, Transport: api.transport,
		Granted: func() bool { return true }, Log: e2eLog{}, Interval: time.Hour,
	}).Run(ctx)
	if !written {
		t.Fatalf("%s: the sweep wrote no reading within 10s", name)
	}
}

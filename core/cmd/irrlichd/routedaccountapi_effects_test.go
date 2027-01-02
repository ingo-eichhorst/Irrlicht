package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/deepseekaccountapi"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/kimiaccountapi"
	"irrlicht/core/adapters/outbound/minimaxaccountapi"
	"irrlicht/core/adapters/outbound/openrouteraccountapi"
	"irrlicht/core/adapters/outbound/zaiaccountapi"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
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

// startedHosts records the host of every sweep that logs its start.
type startedHosts struct {
	e2eLog
	lines []string
}

func (l *startedHosts) LogInfo(_, _, msg string) { l.lines = append(l.lines, msg) }

// Target of R1 and R2 in tools/lib/openrouter-balance-mutations_test.sh.
// Every declared routed provider has its consent row and a sweep of its own,
// built by the functions runDaemon calls. That runDaemon starts them is
// TestDaemonStartupSmoke's assertEveryRoutedSweepStarted.
func TestRoutedAccountProviders_EachHasItsRowAndItsSweep(t *testing.T) {
	rows := map[string]int{}
	for _, a := range declaredConsentCatalog() {
		rows[a.Identity.Name]++
	}
	log := &startedHosts{}
	done, cancel := context.WithCancel(context.Background())
	cancel() // Run still logs its start and does its first sweep, over no session
	for i, sweeper := range routedAccountSweepers(routedAccountAPIs(e2eLog{}, services.NewAccountPoller()), nil, filesystem.NewWithDir(t.TempDir()), nil, log) {
		if sweeper == nil {
			t.Fatalf("sweep %d was not built from the production parts", i)
		}
		sweeper.Run(done)
	}
	if len(log.lines) != len(routedAccountProviders) {
		t.Errorf("%d sweeps for %d declared providers", len(log.lines), len(routedAccountProviders))
	}
	for _, provider := range routedAccountProviders {
		if rows[provider.permission] != 1 {
			t.Errorf("%s has %d consent rows, want 1", provider.permission, rows[provider.permission])
		}
		if !slices.Contains(log.lines, services.SweepStartedMessage(provider.key.Hosts()...)) {
			t.Errorf("%s is declared, but no sweep polls %s", provider.permission, provider.key.Host)
		}
	}
}

// An adapter package that declares a routedkey.Provider and is missing from
// routedAccountProviders would have neither a consent row nor a sweep, and
// nothing else would say so.
func TestRoutedAccountProviders_ListEveryPackageThatDeclaresOne(t *testing.T) {
	listed := map[string]bool{}
	for _, provider := range routedAccountProviders {
		listed[provider.key.Package] = true
	}
	sources, err := filepath.Glob("../../adapters/outbound/*/*.go")
	if err != nil {
		t.Fatal(err)
	}
	declaring := 0
	for _, path := range sources {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), "= routedkey.Provider{") {
			continue
		}
		declaring++
		if pkg := filepath.Base(filepath.Dir(path)); !listed[pkg] {
			t.Errorf("%s declares a routed provider that routedAccountProviders does not list", pkg)
		}
	}
	if declaring != len(routedAccountProviders) {
		t.Errorf("found %d declaring packages for %d listed providers", declaring, len(routedAccountProviders))
	}
}

// routedAccountBodies is one readable answer per routed provider, by its
// permission name, to every destination it has.
var routedAccountBodies = map[string]string{
	zaiaccountapi.Name: `{"code":200,"success":true,"data":{"level":"lite","limits":[` +
		`{"type":"CREDIT_LIMIT","unit":3,"number":5,"usage":2000,"currentValue":2,"remaining":1997,"percentage":1,"nextResetTime":1795284966038}]}}`,
	deepseekaccountapi.Name: `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"1.00","granted_balance":"0.00","topped_up_balance":"1.00"}]}`,
	// Its reset is still to come: a MiniMax window that has reset is not published.
	minimaxaccountapi.Name: `{"model_remains":[{"model_name":"general","current_interval_used_percent":"8%","current_interval_total_percent":"100%",` +
		`"current_interval_status":1,"end_time":` + strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10) + `,"current_weekly_status":3}],"base_resp":{"status_code":0}}`,
	// Like MiniMax's, its window has to end after now.
	kimiaccountapi.Name:       `{"usages":{"limit_5h":{"used_ratio":0.3,"reset_time":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}}}`,
	openrouteraccountapi.Name: `{"data":{"byok_usage":0,"limit":5,"limit_remaining":4,"total_credits":9,"total_usage":1}}`,
}

// routedFleet is every routed provider's account API over one shared poller, each
// with a transport of its own that answers from routedAccountBodies.
type routedFleet struct {
	apis       []routedAccountAPI
	transports map[string]*fixedBodyTransport // by permission name
}

func newRoutedFleet(t *testing.T) *routedFleet {
	t.Helper()
	poller := services.NewAccountPoller()
	fleet := &routedFleet{transports: map[string]*fixedBodyTransport{}}
	for _, provider := range routedAccountProviders {
		id := provider.permission
		if routedAccountBodies[id] == "" {
			t.Fatalf("routedAccountBodies has no answer for %s", id)
		}
		reader, err := provider.newReader(func(string, map[string]struct{}) (map[string]string, error) {
			return map[string]string{"ANTHROPIC_BASE_URL": "https://" + provider.key.Host + "/anthropic", "ANTHROPIC_AUTH_TOKEN": provider.key.KeyPrefix + "k-" + id}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		fleet.transports[id] = &fixedBodyTransport{body: routedAccountBodies[id]}
		fleet.apis = append(fleet.apis, newRoutedAccountAPI(provider, poller, fleet.transports[id], reader))
	}
	return fleet
}

func (f *routedFleet) sweepAll(t *testing.T) {
	t.Helper()
	for _, api := range f.apis {
		sweepOnce(t, api.provider.permission, api)
	}
}

func (f *routedFleet) fetches(provider routedAccountProvider) int {
	return int(f.transports[provider.permission].calls.Load())
}

// requireCachedSecondSweep checks after two sweeps that only the first one
// fetched, once per destination.
func (f *routedFleet) requireCachedSecondSweep(t *testing.T) {
	t.Helper()
	for _, provider := range routedAccountProviders {
		if got, want := f.fetches(provider), polledDestinations(provider); got != want {
			t.Fatalf("%s: fetches = %d before the revoke, want %d (the second sweep reads the cache)", provider.permission, got, want)
		}
	}
}

// routedConsentRows is the production consent catalog with only the effects of
// the routed providers in it.
func routedConsentRows(apis []routedAccountAPI) []agent.Agent {
	return consentCatalog(nil, accountQuotaConsentEffects(museAccountAPI{}, apis, mistralVibeAPI{}, copilotAccountAPI{}, antigravityUsage{}))
}

// revoke turns off the consent row called permission, as the daemon offers it.
func (f *routedFleet) revoke(t *testing.T, permission string) {
	t.Helper()
	revoked := false
	for _, row := range routedConsentRows(f.apis) {
		if row.Identity.Name == permission {
			if err := row.Permissions[0].Remove(); err != nil {
				t.Fatal(err)
			}
			revoked = true
		}
	}
	if !revoked {
		t.Fatalf("the consent catalog has no %s row", permission)
	}
}

// polledDestinations is how many of the provider's destinations one session on
// key.Host sends to: that host's only, and a provider with regions has more.
func polledDestinations(provider routedAccountProvider) int {
	n := 0
	for _, d := range provider.destinations {
		if strings.HasPrefix(d.URL, "https://"+provider.key.Host+"/") {
			n++
		}
	}
	return n
}

// TestRoutedAccountAPI_StopRevokesItsOwnProviderOnly drives every routed
// provider over the one shared poller, through the consent rows the daemon
// offers: turning one row off drops that provider's cached readings at once
// and leaves the others' alone. A row wired to the wrong provider's effects,
// or a provider whose Stop, reader and sweep name different billing
// providers, fails here.
func TestRoutedAccountAPI_StopRevokesItsOwnProviderOnly(t *testing.T) {
	for _, stopped := range routedAccountProviders {
		t.Run(stopped.permission, func(t *testing.T) {
			fleet := newRoutedFleet(t)
			fleet.sweepAll(t)
			fleet.sweepAll(t)
			fleet.requireCachedSecondSweep(t)

			fleet.revoke(t, stopped.permission)
			fleet.sweepAll(t)
			for _, provider := range routedAccountProviders {
				want := polledDestinations(provider)
				if provider.permission == stopped.permission {
					want *= 2
				}
				if got := fleet.fetches(provider); got != want {
					t.Errorf("after revoking %s, %s: fetches = %d, want %d", stopped.permission, provider.permission, got, want)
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

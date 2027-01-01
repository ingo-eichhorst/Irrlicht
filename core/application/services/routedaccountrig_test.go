package services

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// regionRig is balanceRig for a provider with several hosts: with the production
// key reader over settings held in memory, and a record of which destination each
// request went to.
type regionRig struct {
	*balanceRig
	settings map[string]map[string]string // settings file -> env block
	sent     []string                     // "destination key"
	sentAt   []time.Time
}

func newRegionRig(t *testing.T, provider routedkey.Provider, build func(RoutedAccountSweeperDeps) *RoutedAccountSweeper) *regionRig {
	t.Helper()
	r := &regionRig{settings: map[string]map[string]string{}}
	reader, err := routedkey.NewReader(provider, func(path string, _ map[string]struct{}) (map[string]string, error) {
		return r.settings[path], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.balanceRig = newBalanceRig(t, func(deps RoutedAccountSweeperDeps) *RoutedAccountSweeper {
		deps.Credentials, deps.Transport = reader, r
		return build(deps)
	})
	return r
}

func (r *regionRig) Fetch(ctx context.Context, req outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
	r.sent = append(r.sent, req.DestinationKey+" "+req.Credential.Reveal())
	r.sentAt = append(r.sentAt, r.clock)
	return r.balanceRig.Fetch(ctx, req)
}

// addRoute stores a session routed to route by a settings file that names base
// and holds key.
func (r *regionRig) addRoute(id, route, base, key string) {
	file := "/" + id + "/.claude/settings.local.json"
	r.settings[file] = map[string]string{"ANTHROPIC_BASE_URL": base, "ANTHROPIC_AUTH_TOKEN": key}
	r.save(&session.SessionState{SessionID: id, Adapter: "claude-code",
		Route: &session.RouteObservation{Status: session.RouteObserved, Endpoint: route, Source: "settings:local", SettingsFile: file}})
}

// used is what a session shows: "8/19", or "nothing".
func (r *regionRig) used(id string) string {
	s := r.reading(id)
	if s == nil {
		return "nothing"
	}
	var out []string
	for _, w := range s.Windows {
		out = append(out, fmt.Sprint(w.UsedPercent))
	}
	return strings.Join(out, "/")
}

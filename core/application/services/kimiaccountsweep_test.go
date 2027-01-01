package services

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/kimiaccountapi"
	outbound "irrlicht/core/ports/outbound"
)

const (
	kimiRoute       = "https://api.kimi.com/coding/"
	kimiGlobalRoute = "https://api.kimi.ai/coding/"
	kimiTestKey     = "not-a-real-kimi-key"
)

func newKimiRig(t *testing.T) *regionRig {
	t.Helper()
	r := newRegionRig(t, kimiaccountapi.KeyProvider, NewKimiAccountSweeper)
	r.answer = func(string) (string, error) { return kimiQuota(r.clock), nil }
	return r
}

// kimiQuota is a body with used ratios whose windows reset one hour and five
// days from now.
func kimiQuota(now time.Time) string {
	return fmt.Sprintf(`{"usages":{"limit_5h":{"used_ratio":0.3,"reset_time":%q},"limit_7d":{"used_ratio":0.2,"reset_time":%q}}}`,
		now.Add(time.Hour).UTC().Format(time.RFC3339), now.Add(120*time.Hour).UTC().Format(time.RFC3339))
}

// Target of K1 in tools/lib/kimi-plan-quota-mutations_test.sh: each key goes to the host
// its own route names.
func TestKimiAccountSweep_AKeyGoesOnlyToItsOwnHost(t *testing.T) {
	r := newKimiRig(t)
	r.addRoute("com", kimiRoute, kimiRoute, "key-com")
	r.addRoute("global", kimiGlobalRoute, kimiGlobalRoute, "key-global")
	r.addRoute("upper", "https://API.KIMI.AI/coding/", "https://API.KIMI.AI/coding/", "key-upper")

	r.tick(0)

	want := []string{"kimi-account-api key-com", "kimi-account-api-global key-global", "kimi-account-api-global key-upper"}
	if !slices.Equal(r.sent, want) {
		t.Errorf("requests = %q, want %q", r.sent, want)
	}
	for _, id := range []string{"com", "global", "upper"} {
		if got := r.used(id); got != "30/20" {
			t.Errorf("session %s shows %s, want 30/20", id, got)
		}
	}
}

// Target of K2: a session that is not routed to one of the plan's hosts, or whose
// settings file names the other one, sends nothing.
func TestKimiAccountSweep_SendsNothingForAnyOtherRoute(t *testing.T) {
	for name, tc := range map[string]struct{ route, base, log string }{
		"file names the other host": {kimiGlobalRoute, kimiRoute, "no current Kimi Code quota reading: kimiaccountapi: credential unavailable: settings-file-names-another-region"},
		"file names another host":   {kimiGlobalRoute, "https://api.moonshot.ai/anthropic", "no current Kimi Code quota reading: kimiaccountapi: credential unavailable: settings-file-no-longer-routes-to-kimi"},
		"pay-as-you-go host":        {"https://api.moonshot.ai/anthropic", "https://api.moonshot.ai/anthropic", ""},
		"lookalike host":            {"https://api.kimi.com.example.com/coding/", "https://api.kimi.com.example.com/coding/", ""},
	} {
		r := newKimiRig(t)
		r.addRoute("a", tc.route, tc.base, kimiTestKey)
		r.tick(0)
		if len(r.sent) != 0 {
			t.Errorf("%s: requests = %q, want none", name, r.sent)
		}
		if got := r.used("a"); got != "nothing" {
			t.Errorf("%s: the session shows %s, want nothing", name, got)
		}
		if log := strings.Join(append(r.log.info, r.log.errs...), "\n"); log != tc.log {
			t.Errorf("%s: log = %q, want %q", name, log, tc.log)
		}
	}
}

// A refused key keeps the last good reading and marks it. An answer that is not a
// reading takes it away, and the log names the reason without repeating the answer.
func TestKimiAccountSweep_WhatFollowsAGoodReading(t *testing.T) {
	for name, tc := range map[string]struct {
		answer             func(string) (string, error)
		used, failure, log string
	}{
		"a 401": {func(string) (string, error) {
			return "", &outbound.QuotaError{Reason: outbound.QuotaFailureAuthRejected, Detail: "HTTP 401"}
		}, "30/20", "auth_rejected", "auth_rejected"},
		"neither shape": {alwaysAnswer(`{"goods_version":"RESPONSE-CONTENT"}`),
			"nothing", "", "the answer has neither known shape"},
	} {
		r := newKimiRig(t)
		r.addRoute("a", kimiGlobalRoute, kimiGlobalRoute, kimiTestKey)
		r.tick(0)
		if got := r.used("a"); got != "30/20" {
			t.Fatalf("setup: the session shows %s, want 30/20", got)
		}
		r.answer = tc.answer
		for range 6 { // past the five minutes for which a good answer is kept
			r.tick(time.Minute)
		}
		if got := r.used("a"); got != tc.used {
			t.Errorf("%s: the session shows %s, want %s", name, got, tc.used)
		} else if s := r.reading("a"); s != nil && s.RetrievalFailure != tc.failure {
			t.Errorf("%s: retrieval failure = %q, want %q", name, s.RetrievalFailure, tc.failure)
		}
		if log := strings.Join(r.log.info, "\n"); !strings.Contains(log, tc.log) || strings.Contains(log, "RESPONSE-CONTENT") || strings.Contains(log, kimiTestKey) {
			t.Errorf("%s: log = %q, want %q, and nothing of the answer or the key", name, log, tc.log)
		}
	}
}

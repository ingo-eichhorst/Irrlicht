// Package kimiaccountapi reads the plan quota of a Kimi Code subscription (issue
// #2367, epic #2365): one reviewed destination per host, the allowlist parser
// that is also the redaction boundary, and the consent declaration covering the
// key and the request.
//
// Nobody who worked on this had a plan, so Irrlicht has not read a real answer. The
// address comes from Kimi's own coding agent, whose documentation does not name it.
// replaydata/providers/kimi/manifest.json says what is open and holds the command
// that would settle it (live_probe_test.go).
//
// Kimi's pay-as-you-go platform (api.moonshot.ai, api.moonshot.cn) is a separate
// product on other hosts; nothing here reads it.
//
// Nothing here builds a transport or sends a request
// (TestKimiDestinations_NeverDialInTheOrdinarySuite scans this package's
// sources). The daemon's one construction is for
// core/cmd/irrlichd/kimiaccountapi_effects.go, and that package's
// TestKimiAccountAPI_ProductionPathNeverLeavesLoopback drives the production path
// under a loopback-only dial guard.
package kimiaccountapi

import (
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// The destinations' names for outbound.AccountQuotaRequest and
// services.AccountQuotaKey.Scope, one per host.
const (
	DestinationKey       = "kimi-account-api"
	DestinationKeyGlobal = "kimi-account-api-global"
)

// The hosts a session's route may name for it to be bound to a Kimi reading, and
// the hosts the key may be sent to. They are the two that Kimi's own coding agent
// has (DEFAULT_KIMI_CODE_BASE_URL and GLOBAL_KIMI_CODE_BASE_URL in
// packages/account/src/managed-usage.ts, MoonshotAI/kimi-code at fb9d7e33f5c6).
// The table of addresses in docs/AGENTS.md there gives both as the plan's
// Anthropic-compatible hosts, with the path /coding/.
const (
	Host       = "api.kimi.com"
	HostGlobal = "api.kimi.ai"
)

// usagesPath is the path that kimiCodeUsageUrl builds in the same file.
const usagesPath = "/coding/v1/usages"

// The reviewed addresses, one per host.
const (
	UsagesURL       = "https://" + Host + usagesPath
	UsagesURLGlobal = "https://" + HostGlobal + usagesPath
)

// KeyProvider is what routedkey matches a Kimi session's route, settings file and
// key against. It has no KeyPrefix: the docs folder of MoonshotAI/kimi-code at
// fb9d7e33f5c6 does not say how a key of the plan begins.
var KeyProvider = routedkey.Provider{ID: session.ProviderKimi, Package: "kimiaccountapi",
	Host: Host, RegionHosts: []string{HostGlobal}, PlanPaths: []string{"/coding/"}}

// Destinations returns both reviewed outbound.FixedDestinations: plain GETs with no
// body. The one header beside the key is the one that the test of Kimi's client
// pins ("sends only Authorization and Accept headers"). Go's client adds its own
// User-Agent, so none names another client.
func Destinations() []outbound.FixedDestination {
	get := func(key, url string) outbound.FixedDestination {
		return outbound.FixedDestination{Key: key, URL: url, Method: "GET", Headers: map[string]string{"Accept": "application/json"}}
	}
	return []outbound.FixedDestination{get(DestinationKey, UsagesURL), get(DestinationKeyGlobal, UsagesURLGlobal)}
}

// DestinationKeyFor names the destination on host, a routedkey.Credential.Host. Any
// other host gets "", which accountquota.HTTPTransport refuses as an unknown
// destination without sending anything.
func DestinationKeyFor(host string) string {
	switch host {
	case Host:
		return DestinationKey
	case HostGlobal:
		return DestinationKeyGlobal
	}
	return ""
}

// Auth returns the outbound.AuthMethod that Kimi's client uses: a bearer token.
func Auth() outbound.AuthMethod {
	return outbound.AuthMethod{Header: "Authorization", Prefix: "Bearer "}
}

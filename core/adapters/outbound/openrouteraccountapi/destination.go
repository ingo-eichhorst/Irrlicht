// Package openrouteraccountapi is OpenRouter's prepaid-credits integration
// (issue #2009, epic #1977 §10 work package D): the two reviewed
// destinations, the allowlist parsers that are also the redaction boundary,
// the choice of the tightest bound, the key read from the Claude Code
// settings file that routed a session to OpenRouter, and the consent
// declaration covering all of it.
//
// No live probe has run. Requests and response schemas come from
// OpenRouter's documentation, and openrouteraccountapi_live_probe_test.go,
// behind the live_probe build tag, holds the recorded commands that would
// check them.
//
// Nothing here builds a transport or sends a request
// (TestOpenRouterDestinations_NeverDialInTheOrdinarySuite scans this
// package's non-test sources). The daemon's one construction is in
// core/cmd/irrlichd/openrouteraccountapi_effects.go, and that package's
// TestOpenRouterAccountAPI_ProductionPathNeverLeavesLoopback drives the
// production path under a loopback-only dial guard.
package openrouteraccountapi

import (
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// The destinations' names for outbound.AccountQuotaRequest and
// services.AccountQuotaKey.Scope.
const (
	KeyDestinationKey     = "openrouter-account-api-key"
	CreditsDestinationKey = "openrouter-account-api-credits"
)

// Host is the only host a session's route may name for it to be bound to an
// OpenRouter reading, and the host of both URLs. OpenRouter documents
// https://openrouter.ai/api as Claude Code's ANTHROPIC_BASE_URL, with the key
// in ANTHROPIC_AUTH_TOKEN and ANTHROPIC_API_KEY set empty
// (https://openrouter.ai/docs/guides/guides/claude-code-integration, read
// 2026-12-25).
const Host = "openrouter.ai"

const (
	// KeyURL describes the key a request is sent with: its limit, the budget
	// that blocks it first, and its usage. It works with an ordinary key
	// (https://openrouter.ai/docs/api/api-reference/api-keys/get-current-key,
	// read 2026-12-25).
	KeyURL = "https://" + Host + "/api/v1/key"
	// CreditsURL reports the credits of the account behind the key, and is
	// documented to answer 403 to some keys. Which ones is not said in one
	// voice: this page restricts "organization accounts" to a management key
	// or an organization admin's key, while the limits page also names
	// "non-admin inference keys" without that restriction
	// (https://openrouter.ai/docs/api/api-reference/credits/get-credits and
	// https://openrouter.ai/docs/api/reference/limits, read 2026-12-25). No
	// probe has settled it for a personal account's ordinary key.
	CreditsURL = "https://" + Host + "/api/v1/credits"
)

// KeyProvider is what routedkey matches an OpenRouter session's route and
// settings file against.
var KeyProvider = routedkey.Provider{ID: session.ProviderOpenRouter, Package: "openrouteraccountapi", Host: Host}

// Destinations returns both reviewed outbound.FixedDestinations: plain GETs
// with no body.
func Destinations() []outbound.FixedDestination {
	get := func(key, url string) outbound.FixedDestination {
		return outbound.FixedDestination{Key: key, URL: url, Method: "GET", Headers: map[string]string{"Accept": "application/json"}}
	}
	return []outbound.FixedDestination{get(KeyDestinationKey, KeyURL), get(CreditsDestinationKey, CreditsURL)}
}

// Auth returns the outbound.AuthMethod both pages document: the key as a
// bearer token.
func Auth() outbound.AuthMethod {
	return outbound.AuthMethod{Header: "Authorization", Prefix: "Bearer "}
}

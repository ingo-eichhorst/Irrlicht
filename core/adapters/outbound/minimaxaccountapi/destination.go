// Package minimaxaccountapi is MiniMax's coding-plan quota integration (issue
// #2010, epic #1977 §10 work package F): one reviewed destination per region,
// the allowlist parser that is also the redaction boundary, the check for a
// refusal that arrives as HTTP 200, and the consent declaration covering the
// key and the request.
//
// MiniMax sells the plan as M Plan. It was Token Plan before that, and the
// older subscriptions still renew. The same hosts serve its pay-as-you-go API,
// which is a separate product with keys of its own; nothing here reads it.
//
// No authenticated answer has been seen. Requests and response schema come
// from MiniMax's documentation, and minimaxaccountapi_live_probe_test.go,
// behind the live_probe build tag, holds the recorded command that would check
// them.
//
// Nothing here builds a transport or sends a request
// (TestMinimaxDestinations_NeverDialInTheOrdinarySuite scans this package's
// sources). The daemon's one construction is in
// core/cmd/irrlichd/minimaxaccountapi_effects.go, and that package's
// TestMinimaxAccountAPI_ProductionPathNeverLeavesLoopback drives the
// production path under a loopback-only dial guard.
package minimaxaccountapi

import (
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// The destinations' names for outbound.AccountQuotaRequest and
// services.AccountQuotaKey.Scope, one per region.
const (
	DestinationKey      = "minimax-account-api"
	DestinationKeyChina = "minimax-account-api-china"
)

// The hosts a session's route may name for it to be bound to a MiniMax
// reading, and the hosts the key may be sent to. MiniMax's Claude Code guides
// document https://api.minimax.io/anthropic
// (https://platform.minimax.io/docs/m-plan/claude-code.md) and, for China,
// https://api.minimax.cn/anthropic
// (https://platform.minimax.cn/docs/m-plan/claude-code.md), both read
// 2026-12-25. api-us.minimax.io takes a pay-as-you-go key
// (https://platform.minimax.io/docs/api-reference/text-anthropic-api.md), so
// it is not one of them.
const (
	Host      = "api.minimax.io"
	HostChina = "api.minimax.cn"
)

// quotaPath is documented under "Query via API" on
// https://platform.minimax.io/docs/m-plan/usage-rules.md and on the same page
// of platform.minimax.cn, read 2026-12-25. Its last segment says "remains",
// but the percentages it returns are used ones.
const quotaPath = "/backend/account/token_plan/remains_percent"

// The reviewed addresses, one per region.
const (
	QuotaURL      = "https://" + Host + quotaPath
	QuotaURLChina = "https://" + HostChina + quotaPath
)

// PlanKeyPrefix is how every key of the plan begins. A pay-as-you-go key
// begins sk-api- and works on the same hosts, so the prefix is the only thing
// that tells them apart before a request is sent
// (https://platform.minimax.io/docs/m-plan/minimax-cli.md, read 2026-12-25).
const PlanKeyPrefix = "sk-cp-" // #nosec G101 -- the documented start of every plan key, not a credential

// KeyProvider is what routedkey matches a MiniMax session's route, settings
// file and key against.
var KeyProvider = routedkey.Provider{ID: session.ProviderMinimax, Package: "minimaxaccountapi",
	Host: Host, RegionHosts: []string{HostChina}, KeyPrefix: PlanKeyPrefix}

// Destinations returns both reviewed outbound.FixedDestinations: plain GETs
// with no body.
func Destinations() []outbound.FixedDestination {
	get := func(key, url string) outbound.FixedDestination {
		return outbound.FixedDestination{Key: key, URL: url, Method: "GET", Headers: map[string]string{"Accept": "application/json"}}
	}
	return []outbound.FixedDestination{get(DestinationKey, QuotaURL), get(DestinationKeyChina, QuotaURLChina)}
}

// DestinationKeyFor names the destination in the region of host, a
// routedkey.Credential.Host. Any other host gets "", which
// accountquota.HTTPTransport refuses as an unknown destination without
// sending anything.
func DestinationKeyFor(host string) string {
	switch host {
	case Host:
		return DestinationKey
	case HostChina:
		return DestinationKeyChina
	}
	return ""
}

// Auth returns the outbound.AuthMethod the page documents: the key as a bearer
// token.
func Auth() outbound.AuthMethod {
	return outbound.AuthMethod{Header: "Authorization", Prefix: "Bearer "}
}

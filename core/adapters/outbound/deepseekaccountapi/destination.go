// Package deepseekaccountapi is DeepSeek's prepaid-balance integration (issue
// #2009, epic #1977 §10 work package D): the one reviewed destination, the
// allowlist parser that is also the redaction boundary, the key read from the
// Claude Code settings file that routed a session to DeepSeek, and the
// consent declaration covering both.
//
// No live probe has run. The request and the response schema come from
// DeepSeek's documentation, and deepseekaccountapi_live_probe_test.go, behind
// the live_probe build tag, is the recorded command that would check them.
//
// Nothing here builds a transport
// (TestDeepSeekDestination_NeverDialsInTheOrdinarySuite scans this package's
// non-test sources). The daemon's one construction is in
// core/cmd/irrlichd/deepseekaccountapi_effects.go, and that package's
// TestDeepSeekAccountAPI_ProductionPathNeverLeavesLoopback drives the
// production path under a loopback-only dial guard.
//
// DeepSeek the billing provider (session.ProviderDeepSeek) is not the dsh
// coding-agent adapter (core/adapters/inbound/agents/dsh): dsh can be pointed
// at DeepSeek or at any other provider, so nothing here reads or depends on
// that adapter.
package deepseekaccountapi

import (
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// DestinationKey names this destination for outbound.AccountQuotaRequest and
// for services.AccountQuotaKey.Scope.
const DestinationKey = "deepseek-account-api"

// Host is the only host a session's route may name for it to be bound to the
// DeepSeek balance, and the host of BalanceURL. DeepSeek documents
// https://api.deepseek.com/anthropic as Claude Code's ANTHROPIC_BASE_URL
// (https://api-docs.deepseek.com/quick_start/agent_integrations/claude_code/,
// read 2026-12-25).
const Host = "api.deepseek.com"

// BalanceURL is DeepSeek's documented balance endpoint: `GET /user/balance`
// (https://api-docs.deepseek.com/api/get-user-balance/) on the documented
// base URL `https://api.deepseek.com` (https://api-docs.deepseek.com/). Both
// pages read on 2026-10-03.
const BalanceURL = "https://" + Host + "/user/balance"

// KeyProvider is what routedkey matches a DeepSeek session's route and
// settings file against.
var KeyProvider = routedkey.Provider{ID: session.ProviderDeepSeek, Package: "deepseekaccountapi", Host: Host}

// Destination returns the reviewed outbound.FixedDestination for DeepSeek's
// balance endpoint: a plain GET with no body.
func Destination() outbound.FixedDestination {
	return outbound.FixedDestination{
		Key:     DestinationKey,
		URL:     BalanceURL,
		Method:  "GET",
		Headers: map[string]string{"Accept": "application/json"},
	}
}

// Auth returns the outbound.AuthMethod for DeepSeek: the bearer header the
// documented curl example sends (`-H "Authorization: Bearer
// ${DEEPSEEK_API_KEY}"`, https://api-docs.deepseek.com/, read 2026-10-03).
func Auth() outbound.AuthMethod {
	return outbound.AuthMethod{Header: "Authorization", Prefix: "Bearer "}
}

// Package copilotaccountapi is issue #2011's provider ticket: the quota of a
// GitHub Copilot plan, read from the account API of the GitHub account that the
// GitHub CLI is logged in to. It supplies the reviewed destination, the
// credential (ghlogin.go), the allowlist parser that turns the answer into a
// session.RateLimitSnapshot, and the permission that covers all of it.
//
// The endpoint is not documented by GitHub. Its fields are typed in two of
// GitHub's and Microsoft's published sources (VS Code's defaultAccount.ts, the
// Copilot SDK's rpc.ts), and one authenticated answer, for Copilot Free, was
// recorded on 2026-12-25 (testdata/live_probe_2026-12-25_copilot_free.json).
//
// Nothing here dials: the one transport is accountquota.HTTPTransport, built by
// the daemon's wiring in core/cmd/irrlichd. TestPackage_NeverBuildsATransport
// scans this package for that.
package copilotaccountapi

import outbound "irrlicht/core/ports/outbound"

// DestinationKey names the destination for outbound.AccountQuotaRequest and
// services.AccountQuotaKey.Scope.
const DestinationKey = "github-copilot-account-api"

// UserURL is the one address this package's credential is ever sent to. It
// reads the plan and its quota. The CLI's other internal route,
// /copilot_internal/v2/token, mints a token and is not used.
const UserURL = "https://api.github.com/copilot_internal/user"

// Destination is the reviewed GET.
func Destination() outbound.FixedDestination {
	return outbound.FixedDestination{
		Key:     DestinationKey,
		URL:     UserURL,
		Method:  "GET",
		Headers: map[string]string{"Accept": "application/json"},
	}
}

// Auth is the bearer header VS Code sends to the same address
// (chatEntitlementService.ts, request).
func Auth() outbound.AuthMethod {
	return outbound.AuthMethod{Header: "Authorization", Prefix: "Bearer "}
}

package zaiaccountapi

import (
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/domain/session"
)

// KeyProvider is what routedkey matches a Z.ai session's route and settings
// file, or an agent's own login, against. The plan is used at /api/coding/ (Pi)
// and at /api/anthropic (Claude Code, #2010 probe). /api/paas/v4 on the same host
// is the pay-as-you-go API.
var KeyProvider = routedkey.Provider{ID: session.ProviderZai, Package: "zaiaccountapi", Host: Host,
	PlanPaths: []string{"/api/coding/", "/api/anthropic/"}}

// Reasons a CredentialUnavailableError carries, under the names this package
// had before routedkey held them.
const (
	ReasonRouteNotFromSettings = routedkey.ReasonRouteNotFromSettings
	ReasonSettingsUnreadable   = routedkey.ReasonSettingsUnreadable
	ReasonSettingsNotZai       = routedkey.ReasonMovedPrefix + session.ProviderZai
	ReasonNoKey                = routedkey.ReasonNoKey
)

// CredentialUnavailableError is the classified "credential unavailable"
// result a Z.ai-routed session gets when no key can be read for it.
type CredentialUnavailableError = routedkey.UnavailableError

// Credential is a resolved key and the fingerprint the poll is keyed by.
type Credential = routedkey.Credential

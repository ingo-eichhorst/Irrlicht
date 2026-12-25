package zaiaccountapi

import (
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/domain/session"
)

// KeyProvider is what routedkey matches a Z.ai session's route and settings
// file against.
var KeyProvider = routedkey.Provider{ID: session.ProviderZai, Package: "zaiaccountapi", Host: Host}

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

// CredentialReader reads the key for a Z.ai-routed session. The read, the
// host re-check and the salted fingerprint are routedkey.Reader's.
type CredentialReader struct{ *routedkey.Reader }

// NewCredentialReader builds a reader over read with a fresh fingerprint salt.
func NewCredentialReader(read routedkey.EnvFileReader) (*CredentialReader, error) {
	r, err := routedkey.NewReader(KeyProvider, read)
	if err != nil {
		return nil, err
	}
	return &CredentialReader{Reader: r}, nil
}

// fingerprint is the shared fingerprint under the name this package's salt
// test calls.
func (r *CredentialReader) fingerprint(key string) string { return r.Fingerprint(key) }

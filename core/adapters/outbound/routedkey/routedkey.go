// Package routedkey reads the API key of a session whose observed route names
// one provider's host, from the settings file that set that route and from
// nowhere else. It is the provider-neutral half of zaiaccountapi's credential
// reader (issue #2010), extracted for issue #2009 so that a provider is a
// Provider literal instead of another copy.
//
// For an agent that names its provider itself and keeps a login for it in a file
// of its own (Pi, issue #2396), it takes that login instead (Reader.ReadLogin,
// login.go).
//
// It never sends a request and never unwraps a key it has returned: the one
// caller of outbound.Credential.Reveal is the accountquota transport.
package routedkey

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"

	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// The settings-file env keys a read may return. The base URL is re-read so
// the key is used only while the file that holds it still routes to the
// provider.
const (
	keyBaseURL   = "ANTHROPIC_BASE_URL"
	keyAuthToken = "ANTHROPIC_AUTH_TOKEN" // #nosec G101 -- an env var NAME, not a credential
	keyAPIKey    = "ANTHROPIC_API_KEY"    // #nosec G101 -- an env var NAME, not a credential
)

var credentialKeys = map[string]struct{}{keyBaseURL: {}, keyAuthToken: {}, keyAPIKey: {}}

// Provider names the provider a route and a key are matched against.
type Provider struct {
	// ID is the billing provider, a session.Provider* constant.
	ID string
	// Package is the provider's adapter package, which prefixes an
	// UnavailableError so a log line names where it came from.
	Package string
	// Host is the host a route may name.
	Host string
	// RegionHosts are further hosts a route may name, each a region of the
	// provider with keys of its own. A key read for one region is never
	// returned for another (Reader.Read), and Credential.Host says which
	// region it is for. Empty for a provider with one host.
	RegionHosts []string
	// KeyPrefix, when set, is how every key of the product this integration
	// reads begins. A key without it is refused (ReasonNotAPlanKey) before it
	// can be handed to anything that sends it. Empty accepts any key.
	KeyPrefix string
	// PlanPaths are the paths on Host, each ending in "/", below which a request
	// is drawn from the plan. An agent's own login is refused when the agent has
	// another address for the provider (Reader.ReadLogin). Without any, every
	// changed address is refused.
	PlanPaths []string
}

// Hosts returns every host a route may name.
func (p Provider) Hosts() []string { return append([]string{p.Host}, p.RegionHosts...) }

// Routes reports whether a redacted route endpoint
// (session.RouteObservation.Endpoint) names Host or one of RegionHosts
// exactly, compared on the parsed hostname and never as a substring: neither
// <host>.example.com nor example.com/<host> qualifies. A Provider with no Host
// matches nothing.
func (p Provider) Routes(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || p.Host == "" {
		return false
	}
	for _, region := range p.RegionHosts {
		if strings.EqualFold(u.Hostname(), region) {
			return true
		}
	}
	return strings.EqualFold(u.Hostname(), p.Host)
}

// hostOf is endpoint's hostname in lower case, "" when it has none.
func hostOf(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// EnvFileReader returns the named env keys from a Claude Code settings file.
// It is claudesettings.ReadEnv, injected by the daemon's wiring so that this
// outbound package does not import an inbound one.
type EnvFileReader func(path string, keys map[string]struct{}) (map[string]string, error)

// Reasons an UnavailableError carries.
const (
	// ReasonRouteNotFromSettings: the route came from the process
	// environment. A key that exists only there is a non-goal (#2010
	// triage): it is never read, so nothing is shown rather than a reading
	// from some other key.
	ReasonRouteNotFromSettings = "route-not-from-settings"
	// ReasonSettingsUnreadable: the route's settings file is gone or does
	// not parse any more.
	ReasonSettingsUnreadable = "settings-file-unreadable"
	// ReasonMovedPrefix plus Provider.ID: the route's settings file no
	// longer names the provider's host, so its key may belong to another
	// provider now.
	ReasonMovedPrefix = "settings-file-no-longer-routes-to-"
	// ReasonNoKey: the file sets neither ANTHROPIC_AUTH_TOKEN nor
	// ANTHROPIC_API_KEY.
	ReasonNoKey = "no-key-in-settings-file"
	// ReasonOtherRegion: the settings file names another of the provider's
	// regions than the observed route does, so its key belongs to that region.
	// A session's route is captured once (services.RouteReader), so a running
	// session shows no reading while the file names the other region; a new
	// session is observed on that region and gets its reading.
	ReasonOtherRegion = "settings-file-names-another-region"
	// ReasonNotAPlanKey: the key does not begin with Provider.KeyPrefix, so it
	// is not a key of the product this integration reads.
	ReasonNotAPlanKey = "not-a-plan-key"
)

// UnavailableError is the classified result a session gets when no key can be
// read for it. It carries no part of the file or the key.
type UnavailableError struct {
	Package string
	Reason  string
}

func (e *UnavailableError) Error() string {
	return e.Package + ": credential unavailable: " + e.Reason
}

// Credential is a resolved key and the fingerprint its poll is keyed by.
type Credential struct {
	Key outbound.Credential
	// Fingerprint identifies the key within one Reader's lifetime, which is
	// one daemon's. It is credential identity, not account identity.
	Fingerprint string
	// Host is the provider host the key's settings file and the route both
	// name, in lower case: for a provider with regions, the only one the key
	// may be sent to. Of an agent's own login it is Provider.Host.
	Host string
}

// refLength is how much of the 64-digit hex fingerprint Ref keeps: 16 digits,
// 64 bits.
const refLength = 16

// Ref is the short opaque name of the key, for the places a key has to be
// told from another one outside the poller: session.RateLimitSnapshot.QuotaID
// on a balance (issue #2009). It is a prefix of the salted fingerprint, so
// like it, it changes at every daemon start and holds no part of the key.
func (c Credential) Ref() string {
	if len(c.Fingerprint) <= refLength {
		return c.Fingerprint
	}
	return c.Fingerprint[:refLength]
}

// Reader reads the key of a session routed to one provider and fingerprints
// it: HMAC-SHA256 under a random salt drawn when the reader is built, once
// per daemon. The salt is never persisted or logged, so a fingerprint cannot
// be matched against a key outside this process, and the key itself is never
// retained by the reader.
type Reader struct {
	provider Provider
	read     EnvFileReader
	salt     []byte
}

// NewReader builds a reader for provider over read with a fresh 32-byte salt.
func NewReader(provider Provider, read EnvFileReader) (*Reader, error) {
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("%s: drawing the fingerprint salt: %w", provider.Package, err)
	}
	return &Reader{provider: provider, read: read, salt: salt}, nil
}

// Fingerprint returns key's identity within this reader's lifetime.
func (r *Reader) Fingerprint(key string) string {
	mac := hmac.New(sha256.New, r.salt)
	mac.Write([]byte(key))
	return hex.EncodeToString(mac.Sum(nil))
}

func (r *Reader) unavailable(reason string) (Credential, error) {
	return Credential{}, &UnavailableError{Package: r.provider.Package, Reason: reason}
}

// Read returns the key from the settings file route names
// (session.RouteObservation.SettingsFile) and from nowhere else:
// env.ANTHROPIC_AUTH_TOKEN, falling back to env.ANTHROPIC_API_KEY, and only
// while that file's own ANTHROPIC_BASE_URL still names the provider's host, and
// the same region as the route when the provider has several. A key that does
// not begin with Provider.KeyPrefix is refused, also when ANTHROPIC_API_KEY
// holds one that does: Claude Code takes ANTHROPIC_AUTH_TOKEN first
// (https://code.claude.com/docs/en/authentication, "Authentication
// precedence", read 2026-12-25), so the other one says nothing about what the
// session spends. The caller checks the permission before calling.
//
// Not reconstructed: a higher-precedence settings layer that sets a token
// without a base URL would be the token Claude Code sends, and this reads
// the route file's instead. No probe has exercised that layout.
func (r *Reader) Read(route *session.RouteObservation) (Credential, error) {
	if route == nil || route.SettingsFile == "" {
		return r.unavailable(ReasonRouteNotFromSettings)
	}
	env, err := r.read(route.SettingsFile, credentialKeys)
	if err != nil {
		return r.unavailable(ReasonSettingsUnreadable)
	}
	if !r.provider.Routes(env[keyBaseURL]) {
		return r.unavailable(ReasonMovedPrefix + r.provider.ID)
	}
	host := hostOf(env[keyBaseURL])
	if len(r.provider.RegionHosts) > 0 && host != hostOf(route.Endpoint) {
		return r.unavailable(ReasonOtherRegion)
	}
	key := env[keyAuthToken]
	if key == "" {
		key = env[keyAPIKey]
	}
	return r.credential(key, host)
}

// credential is key for host, unless it is no key of the provider's plan.
func (r *Reader) credential(key, host string) (Credential, error) {
	if key == "" {
		return r.unavailable(ReasonNoKey)
	}
	if !strings.HasPrefix(key, r.provider.KeyPrefix) {
		return r.unavailable(ReasonNotAPlanKey)
	}
	return Credential{Key: outbound.NewCredential(key), Fingerprint: r.Fingerprint(key), Host: host}, nil
}

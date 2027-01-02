package routedkey

import (
	"errors"
	"testing"

	"irrlicht/core/domain/session"
)

var planProvider = Provider{ID: "acme", Package: "acmeaccountapi", Host: "api.acme.test", RegionHosts: []string{"api.acme.cn"},
	PlanPaths: []string{"/api/coding/", "/api/anthropic/"}}

func storedLogin(login string, addresses ...string) LoginFileReader {
	return func(transcriptPath, provider string) (string, []string, error) {
		if transcriptPath != "/t.jsonl" || provider != planProvider.ID {
			return "", nil, errors.New("asked for something else")
		}
		return login, addresses, nil
	}
}

func loginReasonOf(t *testing.T, provider Provider, read LoginFileReader) string {
	t.Helper()
	r, err := NewReader(provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := r.ReadLogin(read, "/t.jsonl")
	if err == nil {
		if cred.Key.IsZero() || cred.Fingerprint == "" || cred.Host != provider.Host {
			t.Errorf("credential = %+v, want a key for %s", cred, provider.Host)
		}
		return "read"
	}
	var unavailable *UnavailableError
	if !errors.As(err, &unavailable) || unavailable.Package != provider.Package || !cred.Key.IsZero() {
		t.Errorf("a refusal gave %+v and %v, want no key and an UnavailableError", cred, err)
		return ""
	}
	return unavailable.Reason
}

// The login is for the address the agent uses it at. The same host is not
// enough: a provider sells another product at another path of it.
func TestReader_ReadLogin_OnlyAtThePlansOwnAddress(t *testing.T) {
	moved := ReasonLoginMovedPrefix + planProvider.ID
	for address, want := range map[string]string{
		"https://api.acme.test/api/coding/paas/v4":       "read",
		"https://API.acme.test:443/api/coding":           "read",
		"https://api.acme.test/api/anthropic":            "read",
		"https://api.acme.test/api/paas/v4":              moved,
		"https://api.acme.test/api/coding/../paas/v4":    moved,
		"https://api.acme.test/api/codingplan":           moved,
		"https://api.acme.test":                          moved,
		"http://api.acme.test/api/coding/paas/v4":        moved,
		"https://api.acme.test:8443/api/coding/paas/v4":  moved,
		"https://api.acme.cn/api/coding/paas/v4":         moved,
		"https://proxy.example/api/coding/paas/v4":       moved,
		"https://api.acme.test.example/api/coding/":      moved,
		"https://api.acme.test@proxy.example/api/coding": moved,
		"$ACME_BASE_URL":                                 moved,
		"%":                                              moved,
	} {
		if got := loginReasonOf(t, planProvider, storedLogin("k", address)); got != want {
			t.Errorf("%s: %s, want %s", address, got, want)
		}
	}
	if got := loginReasonOf(t, planProvider, storedLogin("k")); got != "read" {
		t.Errorf("no configured address: %s, want the login", got)
	}
	// One model of the provider at another address is enough.
	if got := loginReasonOf(t, planProvider, storedLogin("k", "https://api.acme.test/api/coding/paas/v4", "https://proxy.example/")); got != moved {
		t.Errorf("one of two addresses elsewhere: %s, want %s", got, moved)
	}
	noPaths := planProvider
	noPaths.PlanPaths = nil
	if got := loginReasonOf(t, noPaths, storedLogin("k", "https://api.acme.test/api/coding/")); got != moved {
		t.Errorf("a provider without plan paths accepted an address: %s", got)
	}
}

func TestReader_ReadLogin_RefusesWhatIsNoKeyOfThePlan(t *testing.T) {
	prefixed := planProvider
	prefixed.KeyPrefix = "sk-plan-"
	if got := loginReasonOf(t, prefixed, storedLogin("sk-other-1")); got != ReasonNotAPlanKey {
		t.Errorf("a key of another product: %s, want %s", got, ReasonNotAPlanKey)
	}
	if got := loginReasonOf(t, planProvider, storedLogin("")); got != ReasonNoKey {
		t.Errorf("an empty login: %s, want %s", got, ReasonNoKey)
	}
	failing := func(string, string) (string, []string, error) { return "k", nil, errors.New("expired") }
	if got := loginReasonOf(t, planProvider, failing); got != "expired" {
		t.Errorf("the agent's own reason: %q, want %q", got, "expired")
	}
}

// One key is one poll, in whichever file it is stored.
func TestReader_ReadLogin_FingerprintsLikeTheSettingsFile(t *testing.T) {
	const base = "https://api.acme.test/api/anthropic"
	r, err := NewReader(planProvider, func(string, map[string]struct{}) (map[string]string, error) {
		return map[string]string{"ANTHROPIC_BASE_URL": base, "ANTHROPIC_AUTH_TOKEN": "shared"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	settings, err := r.Read(&session.RouteObservation{Status: session.RouteObserved, Endpoint: base, SettingsFile: "/s"})
	if err != nil {
		t.Fatal(err)
	}
	same, err := r.ReadLogin(storedLogin("shared"), "/t.jsonl")
	if err != nil || same.Fingerprint != settings.Fingerprint || same.Host != settings.Host {
		t.Errorf("the same key: %+v, %v; want fingerprint and host of %+v", same, err, settings)
	}
	if other, _ := r.ReadLogin(storedLogin("another"), "/t.jsonl"); other.Fingerprint == settings.Fingerprint {
		t.Error("two keys have one fingerprint")
	}
}

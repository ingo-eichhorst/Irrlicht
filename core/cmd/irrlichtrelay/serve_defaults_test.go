package main

import "testing"

// TestServeFlagDefaults pins what `irrlichtrelay serve` does with no flags and
// no environment: the listening address, tokens, TLS, browser origins and the
// connection caps. The values are written out on purpose, so that changing a
// default has to change this test and docs/security/secure-defaults.md.
func TestServeFlagDefaults(t *testing.T) {
	for _, env := range []string{envMaxMsgBytes, envMaxConns, envMaxConnsPerIP, envVAPIDSubject} {
		t.Setenv(env, "")
	}
	want := serveConfig{
		addr:    "127.0.0.1:7839",
		tlsCert: "",
		tlsKey:  "",
		auth:    "off",
		// Off, so a relay without tokens stays on loopback.
		allowUnauthenticated: false,
		publicURL:            "",
		originAllowlist:      "", // loopback origins only, see TestOriginChecker
		dataDirFlag:          "",
		vapidSubject:         "",
		lim:                  limits{maxMsgBytes: 1 << 20, maxConns: 256, maxConnsPerIP: 32},
	}
	if got := parseServeFlags(nil); got != want {
		t.Errorf("parseServeFlags(nil) =\n  %+v\nwant\n  %+v", got, want)
	}
}

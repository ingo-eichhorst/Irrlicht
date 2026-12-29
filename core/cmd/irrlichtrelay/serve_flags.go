package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
)

const (
	envUIDir         = "IRRLICHT_UI_DIR"
	envMaxMsgBytes   = "IRRLICHT_RELAY_MAX_MSG_BYTES"
	envMaxConns      = "IRRLICHT_RELAY_MAX_CONNS"
	envMaxConnsPerIP = "IRRLICHT_RELAY_MAX_CONNS_PER_IP"
	envVAPIDSubject  = "IRRLICHT_RELAY_VAPID_SUBJECT"
)

// defaultVAPIDSubject is the RFC 8292 §2.1 `sub` claim used when the
// operator names none. The claim is mandatory in practice — Apple Web Push
// and Mozilla autopush reject a JWT without it — so the choice is between a
// default and refusing to serve push at all, and a relay that will not start
// because nobody typed a contact address is a worse failure than one that
// identifies the software instead of its operator. It is a real https: URI
// that describes what is pushing, which is what a push service reaching for
// `sub` is looking for; an operator who wants to be reachable personally
// sets --vapid-subject to their own mailto:.
const defaultVAPIDSubject = "https://github.com/ingo-eichhorst/Irrlicht"

// envInt64 returns the int64 value of env var name, or def when unset/unparseable.
func envInt64(name string, def int64) int64 {
	if v, err := strconv.ParseInt(os.Getenv(name), 10, 64); err == nil {
		return v
	}
	return def
}

// envInt returns the int value of env var name, or def when unset/unparseable.
func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

// tokensFileFlag is the --auth flag value (bare or "tokens-file:PATH"-prefixed)
// that selects the hashed bearer-token store, and the sentinel compared
// against a stripped prefix to detect the bare (no-path) form.
const tokensFileFlag = "tokens-file"

// allowUnauthenticatedFlag is the name of the flag that lets a relay without
// tokens listen beyond loopback.
const allowUnauthenticatedFlag = "allow-unauthenticated"

// serveConfig holds the parsed `serve` flags.
type serveConfig struct {
	addr                 string
	tlsCert              string
	tlsKey               string
	auth                 string
	allowUnauthenticated bool
	publicURL            string
	originAllowlist      string
	dataDirFlag          string
	vapidSubject         string
	lim                  limits
}

// parseServeFlags parses the `serve` flag set, seeding the connection-cap
// defaults from env when set (env < flag), mirroring IRRLICHT_UI_DIR.
func parseServeFlags(args []string) serveConfig {
	fs := flag.NewFlagSet("irrlichtrelay serve", flag.ExitOnError)
	// Loopback by default: a no-auth relay must not be reachable from the LAN
	// unless explicitly asked. Pass --addr 0.0.0.0:7839 to expose it, together
	// with --auth: refuseExposureWithoutAuth stops the start otherwise.
	addr := fs.String("addr", "127.0.0.1:7839", "TCP address to listen on; defaults to loopback (use 0.0.0.0:7839 to expose on the LAN)")
	tlsCert := fs.String("tls-cert", "", "PEM certificate file for native TLS (wss://); pair with --tls-key")
	tlsKey := fs.String("tls-key", "", "PEM private-key file for native TLS (wss://); pair with --tls-cert")
	auth := fs.String("auth", "off", "authentication: 'off' (trusted LAN, accept any hello) or 'tokens-file[:PATH]' (verify a hashed bearer token; PATH defaults to <data-dir>/tokens.json)")
	allowUnauthenticated := fs.Bool(allowUnauthenticatedFlag, false, "start on an address beyond loopback with --auth off: anyone who can reach it reads every session and can send sessions as a daemon")
	publicURL := fs.String("public-url", "", "phone-reachable HTTPS origin used for Elfdans QR pairing (for example https://relay.example.com)")
	originAllowlist := fs.String("origin-allowlist", "", "comma-separated hosts the relay is reached under: allowed as Origin of browser WS clients (empty = loopback origins only) and, with --auth off, as Host of any request")
	dataDirFlag := fs.String(dataDirFlagName, "", "state directory for the tokens file (default: $IRRLICHT_HOME or ~/.local/share/irrlicht)")
	vapidSubject := fs.String("vapid-subject", os.Getenv(envVAPIDSubject), "contact `uri` signed into every push JWT as the VAPID sub claim: mailto: or https: (RFC 8292 §2.1); empty uses "+defaultVAPIDSubject)
	def := defaultLimits()
	maxMsgBytes := fs.Int64("max-msg-bytes", envInt64(envMaxMsgBytes, def.maxMsgBytes), "max inbound WebSocket message size in bytes (0 disables)")
	maxConns := fs.Int("max-conns", envInt(envMaxConns, def.maxConns), "max total concurrent connections (0 disables)")
	// Keyed on the direct peer address (X-Forwarded-For is not trusted in v1), so
	// behind a reverse proxy or shared NAT every client collapses to one IP and
	// this becomes a de-facto global cap — set 0 to disable it in that topology.
	maxConnsPerIP := fs.Int("max-conns-per-ip", envInt(envMaxConnsPerIP, def.maxConnsPerIP), "max concurrent connections per remote IP (0 disables; meaningless behind a proxy/NAT — see --max-conns)")
	_ = fs.Parse(args)
	return serveConfig{
		addr:                 *addr,
		tlsCert:              *tlsCert,
		tlsKey:               *tlsKey,
		auth:                 *auth,
		allowUnauthenticated: *allowUnauthenticated,
		publicURL:            *publicURL,
		originAllowlist:      *originAllowlist,
		dataDirFlag:          *dataDirFlag,
		vapidSubject:         *vapidSubject,
		lim:                  limits{maxMsgBytes: *maxMsgBytes, maxConns: *maxConns, maxConnsPerIP: *maxConnsPerIP},
	}
}

// mustValidTLSPair fatals unless --tls-cert and --tls-key are both set or
// both empty.
func mustValidTLSPair(cert, key string) {
	if (cert == "") != (key == "") {
		log.Fatal("--tls-cert and --tls-key must be given together")
	}
}

// refuseExposureWithoutAuth returns an error when addr is reachable from
// another machine and the relay has no bearer tokens. TLS encrypts the wire but
// does NOT authenticate the peer, so such a bind is wide open regardless of TLS
// — anyone who can reach it reads every session and can inject as a daemon.
// (A reverse proxy that terminates TLS still binds the relay on loopback, so
// this only fires on a real exposure.)
//
// It used to be a warning in the log, which nobody reads on a relay that works.
// allowed is --allow-unauthenticated, for an address that only trusted machines
// reach, such as a container port published on loopback: the warning stays then.
func refuseExposureWithoutAuth(addr string, store *authStore, allowed bool) error {
	if store != nil || isLoopback(addr) {
		return nil
	}
	if !allowed {
		return fmt.Errorf("refusing to listen on %s without tokens: anyone who can reach this address could read every session and send sessions as a daemon. "+
			"Start with --auth tokens-file (TLS alone does not authenticate), or listen on 127.0.0.1. "+
			"If only trusted machines can reach this address, add --%s", addr, allowUnauthenticatedFlag)
	}
	log.Printf("WARNING: binding %s with no --auth — anyone who can reach this address can read every session and inject as a daemon. Enable --auth (TLS alone does not authenticate), or restrict access at the network layer.", addr)
	return nil
}

// resolveVAPIDSubject validates the operator's --vapid-subject (or
// IRRLICHT_RELAY_VAPID_SUBJECT), falling back to defaultVAPIDSubject when
// it is empty. An unset subject is therefore never a failure; a SET one that
// is neither a mailto: nor an https: URI is, because RFC 8292 §2.1 admits
// only those two and a push service rejecting the JWT reports it as a 4xx
// per push, on the device, where nobody is looking. runServe checks it
// before it knows whether push is even enabled, so a bad value is refused
// under --auth off too: a flag that is quietly ignored is how an operator
// finds out at the wrong moment.
func resolveVAPIDSubject(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return defaultVAPIDSubject, nil
	}
	if !strings.HasPrefix(v, "mailto:") && !strings.HasPrefix(v, "https://") {
		return "", fmt.Errorf("--vapid-subject %q must be a mailto: or https: URI (RFC 8292 §2.1)", v)
	}
	return v, nil
}

// splitCSV trims and drops empties from a comma-separated flag value.
func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// isLoopback reports whether a listen address binds only the loopback
// interface, so the exposure check fires only on a LAN/public bind.
func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if host == "" {
		return false // empty host means all interfaces
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

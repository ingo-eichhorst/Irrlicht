package main

import (
	"fmt"
	"log"
	"net/http"
	"strings"

	"irrlicht/core/adapters/outbound/httputil"
)

// knownHostsOnly applies httputil.HostPolicy to next on a relay without
// tokens: the --addr host, the hosts in --origin-allowlist and the host of
// --public-url, besides what every policy accepts. With --auth on it returns
// next unchanged, because session data then needs a token under any host name.
//
// publicURL is the origin resolvePairingHandoff accepted, or "".
func knownHostsOnly(h *hub, cfg serveConfig, publicURL string, next http.Handler) http.Handler {
	if h.auth != nil {
		return next
	}
	hosts := append(splitCSV(cfg.originAllowlist), strings.TrimPrefix(publicURL, "https://"))
	policy, unreadable := httputil.NewHostPolicy(cfg.addr, hosts)
	for _, entry := range unreadable {
		log.Printf("host names: ignoring %q — give a host name such as relay.example.com, without scheme, path or wildcard", entry)
	}
	log.Print("host names: with --auth off the relay answers to loopback, the --addr host, the IP address a request arrives on, and the hosts in --origin-allowlist and --public-url")
	return httputil.KnownHostsOnly(policy, h.refuseUnknownHost, next)
}

// refuseUnknownHost answers a request for a host name the relay does not know.
// The log line tells the relay's operator, who may not see the answer the
// client got.
func (h *hub) refuseUnknownHost(w http.ResponseWriter, r *http.Request) {
	h.logReject(remoteIP(r), fmt.Sprintf("unknown host name %q — to allow it, start with --origin-allowlist and this name in the list", r.Host))
	http.Error(w, "forbidden: this relay does not serve this host name. To allow it, start irrlichtrelay with the name in --origin-allowlist.", http.StatusForbidden)
}

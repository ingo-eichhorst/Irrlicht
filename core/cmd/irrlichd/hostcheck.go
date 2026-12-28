package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"

	"irrlicht/core/adapters/outbound/httputil"
	"irrlicht/core/pkg/daemonaddr"
	"irrlicht/core/ports/outbound"
)

// envAllowedHosts is a comma-separated list of extra host names the daemon
// answers to, e.g. "my-mac.local" for a LAN dashboard or the name a reverse
// proxy serves it under. A port in an entry is ignored.
const envAllowedHosts = "IRRLICHT_ALLOWED_HOSTS"

// knownHostsOnly applies the daemon's httputil.HostPolicy to next: the bind
// host and the names in envAllowedHosts, besides what every policy accepts. An
// entry that is not a host name is logged and skipped.
func knownHostsOnly(logger outbound.Logger, next http.Handler) http.Handler {
	policy, unreadable := httputil.NewHostPolicy(daemonaddr.BindAddr(), strings.Split(os.Getenv(envAllowedHosts), ","))
	for _, entry := range unreadable {
		logger.LogError("startup", "", fmt.Sprintf("%s: ignoring %q — give a host name such as my-mac.local, without scheme, path or wildcard", envAllowedHosts, entry))
	}
	return httputil.KnownHostsOnly(policy, refuseUnknownHost, next)
}

// refuseUnknownHost answers a request for a host name the daemon does not know.
func refuseUnknownHost(w http.ResponseWriter, _ *http.Request) {
	http.Error(w, "forbidden: irrlichd does not serve this host name. To allow it, start irrlichd with the name in "+envAllowedHosts+".", http.StatusForbidden)
}

// localhostOnly wraps an HTTP handler to reject requests not originating from
// localhost or Unix sockets. Used to protect sensitive endpoints like pprof.
func localhostOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !httputil.IsLoopbackRequest(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

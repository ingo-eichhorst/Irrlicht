package main

import (
	"fmt"
	"net"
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

// hostPolicy decides which Host header values the daemon answers. Always
// accepted on TCP: loopback names, and the address the connection arrived on,
// which is how a daemon bound to 0.0.0.0 is reached by IP. Ports are not
// compared, so a forwarded port keeps working.
type hostPolicy struct {
	// names holds the bind host and the configured hosts, in hostName form.
	names map[string]bool
}

// newHostPolicy builds the policy from the bind address and the raw
// envAllowedHosts value. It returns the entries it could not read as a host
// name, so the caller can report them.
func newHostPolicy(bindAddr, allowedHosts string) (hostPolicy, []string) {
	p := hostPolicy{names: map[string]bool{}}
	if host := hostName(bindAddr); host != "" {
		p.names[host] = true
	}
	var unreadable []string
	for _, entry := range strings.Split(allowedHosts, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		host := hostName(entry)
		// The slash check catches a URL, whose scheme would otherwise read as
		// a host with "//…" as its port.
		if strings.Contains(entry, "/") || !isHostName(host) {
			unreadable = append(unreadable, entry)
			continue
		}
		p.names[host] = true
	}
	return p, unreadable
}

// hostPolicyFromEnv is newHostPolicy over the daemon's environment. An entry
// that is not a host name is logged and skipped.
func hostPolicyFromEnv(logger outbound.Logger) hostPolicy {
	p, unreadable := newHostPolicy(daemonaddr.BindAddr(), os.Getenv(envAllowedHosts))
	for _, entry := range unreadable {
		logger.LogError("startup", "", fmt.Sprintf("%s: ignoring %q — give a host name such as my-mac.local, without scheme, path or wildcard", envAllowedHosts, entry))
	}
	return p
}

// allows reports whether the daemon answers r, going by its Host header.
func (p hostPolicy) allows(r *http.Request) bool {
	local, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if _, ok := local.(*net.UnixAddr); ok {
		// A Unix socket is addressed by path; its callers put any name here.
		return true
	}
	host := hostName(r.Host)
	if host == "" {
		return false
	}
	if httputil.IsLoopbackHost(host) || p.names[host] {
		return true
	}
	tcp, ok := local.(*net.TCPAddr)
	return ok && host == tcp.IP.String()
}

// knownHostsOnly answers 403 to a request whose Host header p does not accept,
// and passes every other request to next.
func knownHostsOnly(p hostPolicy, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !p.allows(r) {
			http.Error(w, "forbidden: irrlichd does not serve this host name. To allow it, start irrlichd with the name in "+envAllowedHosts+".", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// hostName reduces a host or host:port to the form names are compared in:
// lower case, without port, brackets or trailing dot, and an IP address in its
// canonical spelling.
func hostName(hostport string) string {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return host
}

// isHostName reports whether host, in hostName form, is an IP address or
// consists of the characters a DNS name is written in.
func isHostName(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	return host != "" && strings.Trim(host, "abcdefghijklmnopqrstuvwxyz0123456789-_.") == ""
}

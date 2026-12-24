package httputil

import (
	"net"
	"net/http"
	"strings"
)

// HostPolicy decides which Host header values a server answers. Always
// accepted on TCP: loopback names, and the address the connection arrived on,
// which is how a server bound to 0.0.0.0 is reached by IP. Ports are not
// compared, so a forwarded port keeps working.
type HostPolicy struct {
	// names holds the bind host and the configured hosts, in hostName form.
	names map[string]bool
}

// NewHostPolicy builds the policy from the bind address and the configured
// extra hosts, each a host or host:port. It returns the entries it could not
// read as a host name, so the caller can report them.
func NewHostPolicy(bindAddr string, hosts []string) (HostPolicy, []string) {
	p := HostPolicy{names: map[string]bool{}}
	if host := hostName(bindAddr); host != "" {
		p.names[host] = true
	}
	var unreadable []string
	for _, entry := range hosts {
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

// Allows reports whether the server answers r, going by its Host header.
func (p HostPolicy) Allows(r *http.Request) bool {
	local, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if _, ok := local.(*net.UnixAddr); ok {
		// A Unix socket is addressed by path; its callers put any name here.
		return true
	}
	host := hostName(r.Host)
	if host == "" {
		return false
	}
	if IsLoopbackHost(host) || p.names[host] {
		return true
	}
	tcp, ok := local.(*net.TCPAddr)
	return ok && host == tcp.IP.String()
}

// KnownHostsOnly passes a request whose Host header p accepts to next, and
// every other request to refuse, which writes the 403.
func KnownHostsOnly(p HostPolicy, refuse http.HandlerFunc, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !p.Allows(r) {
			refuse(w, r)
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

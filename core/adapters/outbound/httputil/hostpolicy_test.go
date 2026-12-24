package httputil

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestHostPolicyAllows(t *testing.T) {
	loopback := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 7837}
	lan := &net.TCPAddr{IP: net.IPv4(192, 168, 1, 5), Port: 7837}
	lan6 := &net.TCPAddr{IP: net.ParseIP("fd00::5"), Port: 7837}
	unix := &net.UnixAddr{Name: "/tmp/irrlichd.sock", Net: "unix"}

	for _, tc := range []struct {
		name    string
		bind    string
		allowed string
		local   net.Addr
		host    string
		want    bool
	}{
		{"localhost", "127.0.0.1:7837", "", loopback, "localhost:7837", true},
		{"localhost, no port", "127.0.0.1:7837", "", loopback, "localhost", true},
		{"localhost, upper case and trailing dot", "127.0.0.1:7837", "", loopback, "LOCALHOST.:7837", true},
		{"loopback on a forwarded port", "127.0.0.1:7837", "", loopback, "127.0.0.1:9000", true},
		{"IPv6 loopback", "127.0.0.1:7837", "", loopback, "[::1]:7837", true},
		{"IPv6 loopback, no port", "127.0.0.1:7837", "", loopback, "[::1]", true},

		{"unknown name", "127.0.0.1:7837", "", loopback, "other.example:7837", false},
		{"name that starts with localhost", "127.0.0.1:7837", "", loopback, "localhost.other.example", false},
		{"name that ends in localhost", "127.0.0.1:7837", "", loopback, "other-localhost", false},
		{"no host", "127.0.0.1:7837", "", loopback, "", false},
		{"wildcard address on a loopback bind", "127.0.0.1:7837", "", loopback, "0.0.0.0:7837", false},

		{"wildcard bind, address the connection arrived on", "0.0.0.0:7837", "", lan, "192.168.1.5:7837", true},
		{"wildcard bind, IPv6 address in long spelling", "[::]:7837", "", lan6, "[fd00:0:0:0:0:0:0:5]:7837", true},
		{"wildcard bind, another address", "0.0.0.0:7837", "", lan, "192.168.1.6:7837", false},
		{"wildcard bind, name not configured", "0.0.0.0:7837", "", lan, "my-mac.local:7837", false},
		{"wildcard bind, name configured", "0.0.0.0:7837", "my-mac.local", lan, "my-mac.local:7837", true},
		{"bind to one address", "192.168.1.5:7837", "", lan, "192.168.1.5:7837", true},
		{"bind to a name", "my-mac.local:7837", "", lan, "my-mac.local:7837", true},

		{"configured name, other spelling", "127.0.0.1:7837", " a.example , My-Mac.Local.:7837 ", loopback, "my-mac.local", true},
		{"configured name does not cover its subdomains", "127.0.0.1:7837", "a.example", loopback, "b.a.example", false},
		{"configured address", "0.0.0.0:7837", "203.0.113.7", lan, "203.0.113.7:7837", true},

		{"Unix socket", "127.0.0.1:7837", "", unix, "other.example", true},
		{"local address unknown", "0.0.0.0:7837", "", nil, "192.168.1.5:7837", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, unreadable := NewHostPolicy(tc.bind, strings.Split(tc.allowed, ","))
			if len(unreadable) != 0 {
				t.Fatalf("NewHostPolicy(%q, %q) could not read %q", tc.bind, tc.allowed, unreadable)
			}
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Host = tc.host
			if tc.local != nil {
				r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, tc.local))
			}
			if got := p.Allows(r); got != tc.want {
				t.Errorf("bind %q, allowed %q, local %v: Allows(Host %q) = %v, want %v",
					tc.bind, tc.allowed, tc.local, tc.host, got, tc.want)
			}
		})
	}
}

// Entries that are not host names are reported and add nothing to the policy.
func TestNewHostPolicyReportsUnreadableEntries(t *testing.T) {
	p, unreadable := NewHostPolicy("127.0.0.1:7837", []string{"http://a.example", " *.b.example", "", "good.example", "*"})
	if want := []string{"http://a.example", "*.b.example", "*"}; !reflect.DeepEqual(unreadable, want) {
		t.Errorf("unreadable = %q, want %q", unreadable, want)
	}
	if want := map[string]bool{"127.0.0.1": true, "good.example": true}; !reflect.DeepEqual(p.names, want) {
		t.Errorf("names = %v, want %v", p.names, want)
	}
}

package httputil

import "testing"

func TestIsLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost":         true,
		"LocalHost":         true,
		"127.0.0.1":         true,
		"127.0.0.2":         true,
		"::1":               true,
		"::ffff:127.0.0.1":  true,
		"":                  false,
		"0.0.0.0":           false,
		"192.168.1.5":       false,
		"other.example":     false,
		"localhost.example": false,
		"127.0.0.1.example": false,
	} {
		if got := IsLoopbackHost(host); got != want {
			t.Errorf("IsLoopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestIsLoopbackOrigin(t *testing.T) {
	for origin, want := range map[string]bool{
		"http://localhost:7837":        true,
		"https://localhost":            true,
		"http://127.0.0.1:7839":        true,
		"http://[::1]:7839":            true,
		"":                             false,
		"null":                         false,
		"://malformed":                 false,
		"http://":                      false,
		"localhost:7837":               false,
		"http://192.168.1.5:7839":      false,
		"https://other.example":        false,
		"http://localhost@example.com": false,
	} {
		if got := IsLoopbackOrigin(origin); got != want {
			t.Errorf("IsLoopbackOrigin(%q) = %v, want %v", origin, got, want)
		}
	}
}

package contracttesting

import (
	"fmt"
	"regexp"
	"strings"

	"irrlicht/core/pkg/daemonaddr"
)

// --- helpers ---

// deliveryOn pins the daemon bind address to bindAddr for the rest of the
// sub-test and returns the delivery string the adapter would install there.
func deliveryOn(t armT, h HookInstaller, bindAddr string) string {
	t.Helper()
	t.fixtures.Setenv(daemonaddr.EnvBindAddr, bindAddr)
	return h.EndpointOf(h.Entry())
}

// assertEveryEventDelivers checks each event's installed entry against want and
// against the route's address obligation. Both matter: equality catches an
// installer writing a stale shape, the address check catches the case want
// itself is wrong — because the endpoint stopped following the bind address, or
// because an "address-free" delivery grew an address.
func assertEveryEventDelivers(t armT, h HookInstaller, r deliveryRules, path, want string) {
	t.Helper()
	for _, event := range h.Events {
		got := endpointOfRaw(t, h)(onlyRawEntry(t, h, path, event))
		assertDeliveryIsOurs(t, h, "event "+event, got)
		if got != want {
			t.Errorf("event %s: installed delivery = %q, want %q", event, got, want)
		}
		r.assertAddress(t, "event "+event, got)
	}
}

// assertDeliveryIsOurs fails unless the delivery string carries the sentinel.
//
// It is the vacuity guard for EndpointOf, and it is load-bearing in
// DeliveryAddressFree mode specifically. Inverting obligation 1 from "the two
// deliveries must DIFFER" to "must be IDENTICAL" removed the only assertion
// that proved EndpointOf observed anything at all: an EndpointOf reading a key
// the entry does not carry returns "" for both, and "" is invariant, carries no
// address, and equals the "" that the next sub-test compares against — so the
// whole mode passes 4/4 while asserting nothing. That is not a hypothetical
// slip; the key is the one field that genuinely differs between the wirings
// already in the tree (claudecode and copilot read `url`, codex reads
// `command`).
//
// The sentinel is the right probe because hookjson identifies OUR entries by
// finding it in exactly the field EndpointOf is supposed to be reading, so a
// delivery that does not contain it is either not ours or not being read.
func assertDeliveryIsOurs(t reporter, h HookInstaller, what, delivery string) {
	t.Helper()
	if !strings.Contains(delivery, h.Sentinel) {
		t.Fatalf("%s: %q does not carry Sentinel %q — EndpointOf is not reading the field the installer writes, so every obligation below it is graded against the wrong string",
			what, delivery, h.Sentinel)
	}
}

// hookRoutePrefix is the path every hook receiver the daemon serves is
// registered under. An address-free delivery must not contain it: an adapter
// that embeds the daemon's HTTP route is delivering by URL whatever it declares.
const hookRoutePrefix = "/api/v1/"

// addressShaped matches anything that could pin a delivery to one daemon — a
// scheme, a loopback host, a port-shaped `:<digits>`, a port passed as a flag
// argument, either concrete daemon port as a bare word, or the hook route.
//
// It is deliberately broader than the ":<port>/" fragment assertResolvedPort
// looks for, because the failure it guards is an adapter reintroducing an
// address in SOME spelling — including one no daemon of ours currently uses.
//
// Two of the branches are not decoration. A HARDCODED port is invariant across
// bind addresses, so it slips past the equality half of obligation 1 as well:
// `--port 7837` and a bare `7837` would each otherwise have satisfied BOTH
// halves while writing exactly the #1178 defect into the user's config.
//
// This is the superset of hookbeacon's own TestCommandCarriesNoAddress, which
// states the same rule as a substring list ("7837", "7838", "http://",
// "https://", "localhost", "127.0.0.1", "/api/v1/") over the rendered command.
// Two spellings of one rule can disagree, so this one is built to contain that
// list rather than to parallel it — the ports are taken from daemonaddr instead
// of retyped, so they cannot drift at all.
//
// It is applied to the WHOLE delivery, which for a beacon begins with a
// shell-quoted absolute path, so it is fail-closed on two known false
// positives: a binary path containing `:<digits>` or the literal `localhost`
// (`/home/localhost-dev/bin/irrlichd`) reads as address-shaped. That is the
// deliberate direction — the failure message prints the matched fragment and
// the whole delivery, so the cause is legible — and no layout we ship trips it
// (`/Applications/Irrlicht.app/...`, `/opt/homebrew/bin/...`, `~/.local/bin/...`
// and go's `/var/folders/.../go-build.../b001/...` test paths are all clean).
// The bare-port branch is word-bounded for that reason: a go-build directory
// like `go-build17837293` contains "7837" but is not it.
var addressShaped = regexp.MustCompile(
	`(?i)https?://` +
		`|\b(?:localhost|127\.0\.0\.1|0\.0\.0\.0)\b` +
		`|\[::1\]` +
		`|:\d{2,5}(?:\b|/)` +
		`|\bports?\b[\s=:]*\d{2,5}\b` +
		`|` + regexp.QuoteMeta(hookRoutePrefix) +
		fmt.Sprintf(`|\b(?:%d|%d)\b`, daemonaddr.PortOf(""), daemonaddr.PortOf(AltBindAddr)),
)

// assertNoAddress fails when delivery carries anything address-shaped. This is
// the DeliveryAddressFree counterpart of assertResolvedPort, and it is what
// turns "the beacon happens not to embed a port" into a property the next
// beacon adapter cannot quietly lose.
func assertNoAddress(t reporter, what, delivery string) {
	t.Helper()
	if m := addressShaped.FindString(delivery); m != "" {
		t.Errorf("%s: %q carries the address-shaped fragment %q — an address-free delivery must resolve the daemon at fire time, or it is a stale-port install (#1178) wearing a command entry's clothes", what, delivery, m)
	}
}

// assertResolvedPort fails unless delivery carries the alternate port and no
// longer carries the default one.
func assertResolvedPort(t reporter, what, delivery string) {
	t.Helper()
	if want := portMarker(AltBindAddr); !strings.Contains(delivery, want) {
		t.Errorf("%s: %q does not carry the resolved port %q", what, delivery, want)
	}
	if stale := portMarker(""); strings.Contains(delivery, stale) {
		t.Errorf("%s: %q still carries the default port %q", what, delivery, stale)
	}
}

// portMarker renders the ":<port>/" fragment of bindAddr's endpoint. An empty
// bindAddr yields the default port, which is what daemonaddr falls back to.
func portMarker(bindAddr string) string {
	return fmt.Sprintf(":%d/", daemonaddr.PortOf(bindAddr))
}

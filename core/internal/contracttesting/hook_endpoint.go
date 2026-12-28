// hook_endpoint.go holds the issue #1178 contract every hook-installing agent
// adapter must satisfy, with its delivery and entry checks in
// hook_endpoint_delivery.go and hook_endpoint_entries.go: what it writes into the user's agent config cannot go
// stale when the daemon moves. Like AssertPermissionGated it exists because the
// obligation is a runtime choice an adapter has to opt into — a static check
// cannot see whether an installer baked ":7837" in — and because the
// alternative is a third adapter copying a test file, or (issue #1216, more
// likely) not copying it and silently shipping a hardcoded port.
//
// There are two ways to satisfy that, and the contract holds an adapter to
// whichever one it declares in HookInstaller.Delivery (issue #1453):
//
//   - DeliveryURL — the installed entry CARRIES the daemon's address, so the
//     address it carries has to be the resolved one and a daemon on another
//     port has to rewrite it in place. This is claudecode, codex and copilot.
//   - DeliveryAddressFree — the installed entry carries NO address, because it
//     names the `irrlichd hook-post` beacon (core/pkg/hookbeacon) which reads
//     the daemon's address from the addr file at fire time. This is the route
//     an agent whose hooks only support `command` delivery must take.
//
// The second mode is not an exemption from the first. Address-free delivery
// makes the #1178 stale-port class INEXPRESSIBLE rather than merely fixing it
// again — there is no port in the config to go stale — so the port obligations
// become unsatisfiable by construction, and three of the four measurably fail
// against a working beacon. What the mode asserts instead is that the property
// really was obtained (the line varies with nothing and carries nothing
// address-shaped) and that the failure the beacon NEWLY admits is policed: an
// entry naming a binary path that is no longer the running one must be
// rewritten in place, exactly as a stale port must be. Only the FIRST of the
// four sub-tests differs between the modes; the other three are the same code,
// parameterised by which seed stands in for "what a differently-situated daemon
// left behind" and which address assertion applies.
//
// Declaring the WRONG mode cannot pass quietly, which is the objection
// hook_receipt.go raises against flag-shaped options ("a wiring that silently
// ignored a flag would pass it by accident") and the reason this one is safe:
// the two modes' first obligation are mutually exclusive assertions about the
// same two strings — DeliveryURL requires the delivery to DIFFER between two
// bind addresses, DeliveryAddressFree requires it to be IDENTICAL. A beacon
// adapter that forgets the field is held to the URL obligations and fails; a
// URL adapter that sets it is held to the address-free ones and fails. There is
// no value of Delivery an adapter can be graded under vacuously.
package contracttesting

import (
	"testing"

	"irrlicht/core/pkg/daemonaddr"
)

// AltBindAddr is the non-default bind address AssertHookEndpointFollowsBindAddr
// installs against — the port a `separate`-mode dev daemon and the onboarding
// factory's coexist recorder use. The contract only needs it to differ from the
// default; the specific value keeps failure messages recognizable.
const AltBindAddr = "127.0.0.1:7838"

// DeliveryMode selects which half of the contract an adapter is held to. See
// the file comment for why a mode field rather than a second family: only
// obligation 1 differs, and no value of it grades an adapter vacuously.
type DeliveryMode int

const (
	// DeliveryURL is the zero value: the installed entry carries the daemon's
	// address, whether as an http entry's `url` or embedded in a curl
	// command. Every adapter wired before #1453 is this, and stays this
	// without touching its call site.
	DeliveryURL DeliveryMode = iota

	// DeliveryAddressFree is beacon delivery: the installed entry names the
	// irrlichd binary and an adapter segment, and the address is resolved in
	// the beacon process at fire time. Requires ForeignInstall, because the
	// drift such an install can suffer is a binary path rather than a port
	// and the contract has no environment variable that produces it.
	DeliveryAddressFree
)

// HookInstaller wires one adapter's hook installer into
// AssertHookEndpointFollowsBindAddr. Every field is required except Delivery,
// whose zero value is a route, and ForeignInstall, which only the address-free
// route uses. Between them they cover the only three things that genuinely
// differ per adapter: where the
// config file lives and which env var relocates it (SettingsPath), the
// install/uninstall entry points, and how an installed entry's endpoint is read
// back (EndpointOf) — Claude Code writes a native `type: http` entry whose
// endpoint is its `url`, Codex a `type: command` curl string that embeds it.
type HookInstaller struct {
	// Delivery declares the adapter's delivery route, and therefore which
	// obligations apply. See DeliveryURL / DeliveryAddressFree.
	Delivery DeliveryMode

	// SettingsPath points the installer at a temp config home — by t.Setenv of
	// whatever env var relocates it ($HOME, $CODEX_HOME) — and returns the
	// absolute path of the settings file the installer will write.
	//
	// The contract calls it FIRST in every sub-test and sets
	// daemonaddr.EnvBindAddr itself afterwards, so an implementation that pins
	// the bind address as a side effect (claudecode's withTempHome does) is
	// safe: the contract's own value always wins.
	SettingsPath func(t *testing.T) string

	// Sentinel is the port-independent substring marking our entries — the
	// same value the adapter passes to hookjson.Config. Used to confirm
	// uninstall left nothing of ours behind.
	Sentinel string

	// Events is the adapter's installed hook event list. Every obligation is
	// checked against every event, so an installer that resolves the port for
	// some events and not others is caught.
	Events []string

	// Entry builds the adapter's canonical inner hook object at the CURRENTLY
	// resolved bind address — the same builder the adapter hands to
	// hookjson.Config. Used to learn what endpoint the adapter would install on
	// a given bind address without going near the filesystem.
	Entry func() map[string]interface{}

	// EndpointOf extracts the delivery string carrying the endpoint from an
	// inner hook object: the `url` of an http entry, the whole `command` of a
	// curl entry. Compared for equality between entries, and searched for the
	// port, so returning the whole command is correct.
	EndpointOf func(hook map[string]interface{}) string

	// EnsureInstalled and Uninstall are the adapter's exported entry points.
	EnsureInstalled func() (bool, error)
	Uninstall       func() (bool, error)

	// ForeignInstall leaves behind what a DIFFERENTLY-SITUATED daemon would
	// have installed — the state obligations 3 and 4 both start from. It is
	// required in DeliveryAddressFree mode and ignored in DeliveryURL, where
	// the contract produces the same thing itself by pinning the default bind
	// address and calling EnsureInstalled.
	//
	// For a beacon adapter that means installing against a DIFFERENT irrlichd
	// binary path — hookbeacon.Command takes one explicitly for this reason.
	// Prefer a path that does not exist: an absolute path that has stopped
	// existing is the drift the beacon newly admits (#1373), and it needs no
	// second executable to arrange.
	//
	// Neither way of getting it wrong passes: an entry that is already
	// canonical leaves obligation 3 with modified=false, and one that does not
	// carry Sentinel is not recognized as ours, so EnsureInstalled appends a
	// second matcher group and onlyEntry fails on the entry count. The seed is
	// additionally cross-checked against Sentinel before either obligation
	// runs.
	ForeignInstall func() (bool, error)

	// EntriesOf extracts the inner hook-entry objects an event's raw value in
	// the PARSED JSON settings map holds, regardless of nesting shape (issue
	// #1716). Nil means NestedHookEntries — hookjson's own matcher-group
	// shape, `[ {"matcher": ..., "hooks": [ {...} ] } ]` — which is what every
	// adapter wired before #1716 (claudecode, codex, copilot, gemini-cli)
	// already produces, so none of them need to set this field.
	//
	// It exists because that nesting is not universal: kiro-cli's hooks
	// schema rejects it outright and falls back to a different agent while
	// reporting install success (#1716's own audit), so its entries are FLAT —
	// `[ {"command": ...} ]`, no matcher-group wrapper — and the four
	// obligations built on "read back the one entry an event holds" needed a
	// seam an adapter can supply instead of a shape hardcoded into the
	// traversal. FlatHookEntries is that shape's counterpart, and kiro-cli
	// sets EntriesOf: FlatHookEntries and nothing else in this struct — the
	// two fields below exist for adapters this layer cannot reach at all.
	//
	// This field is deliberately NOT what a TOML-shaped installer
	// (mistral-vibe, #1718) uses. #1718's own audit measured the gap
	// precisely: hooktoml never produces a decoded, generic
	// map[string]interface{} at any point — it works entirely as byte-range
	// edits over the original file bytes (scanSections), and identifies "our"
	// block by bytes.Contains over the WHOLE rendered block's raw text against
	// Sentinel, never by parsing a field back out. A seam typed
	// map[string]interface{} cannot represent that without inventing a parse
	// step that does not exist on that side. See ReadEntries and
	// EndpointOfRaw below, which a TOML adapter uses INSTEAD of this field —
	// EntriesOf stays purely a convenience layer for JSON-shaped adapters,
	// consumed only by ReadEntries's own default implementation.
	EntriesOf func(hooksMap map[string]interface{}, event string) ([]map[string]interface{}, error)

	// ReadEntries reads the settings file at path and returns the RAW bytes
	// of every entry belonging to event, however the format encodes one —
	// for JSON, the marshaled bytes of one inner hook object; for TOML, the
	// exact bytes of one `[[hooks]]` block. Nil means a default built from
	// EntriesOf (in turn defaulting to NestedHookEntries) plus
	// hookjson.ReadSettings plus json.Marshal per entry, which is what every
	// JSON-shaped adapter — every one wired before #1718, and kiro-cli's
	// EntriesOf: FlatHookEntries — satisfies without setting this field.
	//
	// It exists because the READ step itself has to be pluggable, not just
	// the traversal after it (#1718's audit, correcting this seam's own first
	// draft): hooktoml has no "parse to a generic structure" phase for
	// ReadSettings to feed EntriesOf, so an adapter whose config is not
	// JSON — TOML, or any future format — supplies ReadEntries directly and
	// never touches EntriesOf or hookjson.ReadSettings at all. The event
	// parameter is passed through unfiltered when there is nothing to
	// filter: #1718's audit records that hooktoml has no per-event
	// disambiguation today (vibe installs exactly one event, so "the
	// entry" is unambiguous without it) — an adapter's own ReadEntries is
	// free to ignore the parameter for that reason, and this seam does not
	// need to force per-event filtering into existence to be well-formed.
	//
	// An entry's raw bytes are also what hasOurRawEntry checks with a plain
	// bytes.Contains against Sentinel — matching hooktoml's OWN sentinel
	// convention exactly (a substring of the whole rendered block, not a
	// named field), so that check needs no adapter-supplied closure at all,
	// for ANY shape this field can represent.
	ReadEntries func(path, event string) ([][]byte, error)

	// EndpointOfRaw extracts the delivery string from one entry's raw bytes,
	// as ReadEntries returns them. Nil means a default that json.Unmarshals
	// the bytes into a map[string]interface{} and calls EndpointOf on it —
	// exactly what every JSON-shaped adapter already gets from EndpointOf
	// alone, so none of them set this field either.
	//
	// A TOML adapter supplies both ReadEntries and EndpointOfRaw together —
	// #1718's own IsCanonical already works by exact []byte comparison
	// against a freshly-rendered canonical block and never parses a
	// `command` field back out of TOML text, so EndpointOfRaw is the same
	// kind of operation applied to a different substring.
	//
	// Entry/EndpointOf (above) are UNCHANGED and stay map[string]interface{}
	// — they compare what the adapter would install NOW, entirely in memory,
	// against two bind addresses (obligation 1), and never touch the
	// filesystem. An adapter can honestly answer that question with a map
	// even when what it actually persists to disk is raw TOML text, because
	// nothing downstream of Entry()/EndpointOf() reads the file — only
	// ReadEntries/EndpointOfRaw do, which is exactly why the two pairs are
	// independent fields rather than one seam trying to serve both jobs.
	EndpointOfRaw func(entry []byte) string
}

// AssertHookEndpointFollowsBindAddr runs the issue #1178 contract against h, in
// whichever of the two delivery routes h declares.
//
// Four sub-tests run in both routes. Only the FIRST differs:
//
//  1. DeliveryURL — the delivery tracks the bind address and carries the
//     resolved port. DeliveryAddressFree — it does not vary with the bind
//     address at all and carries nothing address-shaped.
//  2. an install writes what the adapter would install now, and is idempotent.
//  3. an entry left by a differently-situated daemon (another port; another
//     irrlichd binary) is still recognized as ours — the sentinel names neither
//     — and rewritten IN PLACE, with no duplicate matcher group appended.
//  4. uninstall is not scoped to the installing daemon, or `irrlichd
//     --uninstall-hooks` run from one leaves another's entries behind.
//
// What it deliberately does NOT assert in address-free mode is that the beacon
// resolves a live daemon's address at fire time. That is the beacon's own
// obligation and is covered where the beacon lives, by
// hookbeacon.TestPostResolvesTheDaemonAddressAtFireTime; this family grades the
// ADAPTER, and an adapter cannot get it wrong or right.
func AssertHookEndpointFollowsBindAddr(t *testing.T, h HookInstaller) {
	t.Helper()
	r := rulesFor(t, h)
	// SettingsPath is called HERE, on the sub-test's real *testing.T, rather
	// than inside each arm. It relocates the adapter's config home and reports
	// its own failures, which is fixture machinery: a home that cannot be
	// relocated must fail the run loudly, never be recorded as the obligation
	// under test firing. Arms take the resolved path.
	t.Run(r.firstName, func(t *testing.T) { r.first(realT(t), h, h.SettingsPath(t)) })
	t.Run(r.installName, func(t *testing.T) {
		assertInstallWritesCanonicalDelivery(realT(t), h, r, h.SettingsPath(t))
	})
	t.Run(r.upgradeName, func(t *testing.T) { assertUpgradedInPlace(realT(t), h, r, h.SettingsPath(t)) })
	t.Run(r.uninstallName, func(t *testing.T) {
		assertUninstallIsNotForeignScoped(realT(t), h, r, h.SettingsPath(t))
	})
}

// deliveryRules is everything that differs between the two routes, selected
// ONCE from h.Delivery.
//
// It replaced a mode field re-consulted in four separate functions. Three of
// those needed a defensive `default:` arm that could never actually run —
// t.Fatalf is runtime.Goexit, so an unrecognized mode terminates the parent
// before any sub-test is created — so the guards read as safety while being
// dead. Selecting once makes "only the first sub-test differs" a fact about the
// code rather than a promise four switches have to keep, and leaves exactly one
// place a third route has to be taught.
type deliveryRules struct {
	// firstName and first are the one obligation that genuinely differs.
	firstName string
	first     func(t armT, h HookInstaller, path string)

	// The remaining three sub-tests are the same functions in both routes and
	// differ only in what they are called.
	installName, upgradeName, uninstallName string

	// assertAddress is the route's address obligation, applied per event.
	assertAddress func(t reporter, what, delivery string)

	// seed leaves behind what a differently-situated daemon installed, and
	// foreign names it for the failure messages of the two obligations built
	// on it.
	seed    func(t armT, h HookInstaller)
	foreign string
}

func rulesFor(t reporter, h HookInstaller) deliveryRules {
	t.Helper()
	switch h.Delivery {
	case DeliveryURL:
		return deliveryRules{
			firstName:     "endpoint_follows_bind_addr",
			first:         assertEndpointFollowsBindAddr,
			installName:   "install_writes_resolved_port",
			upgradeName:   "default_port_install_upgraded_in_place",
			uninstallName: "uninstall_is_not_port_scoped",
			assertAddress: assertResolvedPort,
			seed:          seedDefaultPortInstall,
			foreign:       "a default-port install",
		}
	case DeliveryAddressFree:
		if h.ForeignInstall == nil {
			t.Fatal("DeliveryAddressFree requires ForeignInstall — there is no bind address the contract can vary to produce a drifted install for it")
		}
		return deliveryRules{
			firstName:     "delivery_carries_no_address",
			first:         assertDeliveryCarriesNoAddress,
			installName:   "install_writes_address_free_delivery",
			upgradeName:   "foreign_binary_install_upgraded_in_place",
			uninstallName: "uninstall_is_not_binary_scoped",
			assertAddress: assertNoAddress,
			seed:          seedForeignBinaryInstall,
			foreign:       "an install naming a different irrlichd binary",
		}
	default:
		t.Fatalf("unhandled DeliveryMode %d — every route must name the obligations it runs", h.Delivery)
		return deliveryRules{}
	}
}

// deliveriesOnBothAddrs returns what the adapter would install on the default
// and on the alternate bind address. The two obligation-1 bodies differ only in
// how they compare the pair.
//
// Its caller has already relocated the config home, which matters even though
// this writes nothing: an Entry() that reads anything home-relative must never
// be evaluated against the developer's real agent config. It confirms
// EndpointOf read something at all before either body compares — see
// assertDeliveryIsOurs.
func deliveriesOnBothAddrs(t armT, h HookInstaller) (onDefault, onAlt string) {
	t.Helper()
	onDefault = deliveryOn(t, h, "")
	onAlt = deliveryOn(t, h, AltBindAddr)
	assertDeliveryIsOurs(t, h, "delivery on the default bind address", onDefault)
	return onDefault, onAlt
}

// assertDeliveryCarriesNoAddress is DeliveryAddressFree's obligation 1, and the
// exact inverse of assertEndpointFollowsBindAddr: rather than checking that the
// delivery TRACKS the bind address, it checks that it is independent of it and
// carries no address at all. Both halves are needed. Equality alone would pass
// for an installer that hardcoded "http://localhost:7837/..." — the original
// #1178 defect, which is address-bearing and equally invariant — and the
// no-address check alone would pass for a line that varied for some other
// reason and so could still be written differently by two daemons.
func assertDeliveryCarriesNoAddress(t armT, h HookInstaller, _ string) {
	t.Helper()
	onDefault, onAlt := deliveriesOnBothAddrs(t, h)
	if onDefault != onAlt {
		t.Fatalf("delivery differs between the default and %s bind addresses (%q vs %q) — an address-free install must not vary with %s, or a daemon on another port writes a different line and the whole point of the route is lost",
			AltBindAddr, onDefault, onAlt, daemonaddr.EnvBindAddr)
	}
	// onDefault and onAlt are equal past the Fatalf, so one check covers both.
	assertNoAddress(t, "delivery on both bind addresses", onDefault)
}

// assertEndpointFollowsBindAddr is DeliveryURL's obligation 1 at the source:
// the endpoint the adapter would install is a function of the bind address at
// all. An installer that hardcodes the port fails here first, and most legibly.
func assertEndpointFollowsBindAddr(t armT, h HookInstaller, _ string) {
	t.Helper()
	onDefault, onAlt := deliveriesOnBothAddrs(t, h)
	if onDefault == onAlt {
		t.Fatalf("delivery is identical on the default and %s bind addresses (%q) — the endpoint does not follow %s",
			AltBindAddr, onDefault, daemonaddr.EnvBindAddr)
	}
	assertResolvedPort(t, "delivery on "+AltBindAddr, onAlt)
}

// assertInstallWritesCanonicalDelivery is obligation 2: what actually lands in
// the settings file, plus idempotency on an unchanged bind address. Shared by
// both routes — only r.assertAddress differs.
func assertInstallWritesCanonicalDelivery(t armT, h HookInstaller, r deliveryRules, path string) {
	t.Helper()
	want := deliveryOn(t, h, AltBindAddr)

	if _, err := h.EnsureInstalled(); err != nil {
		t.Fatalf("EnsureInstalled: %v", err)
	}
	assertEveryEventDelivers(t, h, r, path, want)

	modified, err := h.EnsureInstalled()
	if err != nil {
		t.Fatalf("second EnsureInstalled: %v", err)
	}
	if modified {
		t.Error("second install on the same bind address: got modified=true, want false")
	}
}

// assertUpgradedInPlace is obligation 3: an install left by a differently
// situated daemon is recognized as ours and repointed, not orphaned beside a
// duplicate group. What "differently situated" means is r.seed's business.
func assertUpgradedInPlace(t armT, h HookInstaller, r deliveryRules, path string) {
	t.Helper()
	seedForeignInstall(t, h, r, path)
	want := deliveryOn(t, h, AltBindAddr)

	modified, err := h.EnsureInstalled()
	if err != nil {
		t.Fatalf("EnsureInstalled: %v", err)
	}
	if !modified {
		t.Fatalf("expected modified=true when repointing %s — an install left unrepaired here reports healthy while delivering nothing, and no later daemon start converges on it", r.foreign)
	}
	// assertEveryEventDelivers fails on a second matcher group, which is the
	// "upgraded in place, not duplicated" half of this obligation.
	assertEveryEventDelivers(t, h, r, path, want)
}

// assertUninstallIsNotForeignScoped is obligation 4: a daemon cleans up entries
// a differently-situated daemon installed. In DeliveryURL mode that is another
// port; in DeliveryAddressFree mode another binary path, where it additionally
// means Uninstall must not depend on resolving a binary path at all —
// `site/install.sh --uninstall` removes the binary without calling
// --uninstall-hooks, so the entry commonly outlives the path it names.
func assertUninstallIsNotForeignScoped(t armT, h HookInstaller, r deliveryRules, path string) {
	t.Helper()
	seedForeignInstall(t, h, r, path)
	t.fixtures.Setenv(daemonaddr.EnvBindAddr, AltBindAddr)

	modified, err := h.Uninstall()
	if err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if !modified {
		t.Fatalf("expected modified=true removing %s from a daemon on %s", r.foreign, AltBindAddr)
	}
	for _, event := range h.Events {
		if hasOurRawEntry(t, h, path, event) {
			t.Errorf("event %s: %s survived uninstall", event, r.foreign)
		}
	}
}

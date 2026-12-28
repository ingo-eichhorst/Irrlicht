package contracttesting

import (
	"bytes"
	"encoding/json"
	"fmt"

	"irrlicht/core/adapters/inbound/agents/hookjson"
	"irrlicht/core/pkg/daemonaddr"
)

// seedDefaultPortInstall is DeliveryURL's seed: the adapter's own installer run
// under a default-port environment.
func seedDefaultPortInstall(t armT, h HookInstaller) {
	t.Helper()
	t.fixtures.Setenv(daemonaddr.EnvBindAddr, "")
	if _, err := h.EnsureInstalled(); err != nil {
		t.Fatalf("seeding a default-port install: %v", err)
	}
}

// seedForeignBinaryInstall is DeliveryAddressFree's seed. It has to be
// adapter-supplied because no environment variable makes an installer name a
// different binary, where the bind address is one the contract can set itself.
func seedForeignBinaryInstall(t armT, h HookInstaller) {
	t.Helper()
	if _, err := h.ForeignInstall(); err != nil {
		t.Fatalf("seeding an install naming a different irrlichd binary: %v", err)
	}
}

// seedForeignInstall runs the route's seed and then cross-checks it.
//
// Both seeds go through a real installer. Synthesizing the matcher groups by
// hand instead would be a second implementation of what hookjson.EnsureInstalled
// already does, and one that could drift from the shape the adapter actually
// writes.
func seedForeignInstall(t armT, h HookInstaller, r deliveryRules, path string) {
	t.Helper()
	r.seed(t, h)

	// Sentinel is the one field nothing else cross-checks, and a wrong value
	// makes the uninstall-survival assertion pass vacuously — hasOurRawEntry
	// would simply find nothing, for the wrong reason. Confirming the seeded
	// install is matched by the declared sentinel turns that silent hole
	// into a wiring error.
	for _, event := range h.Events {
		if !hasOurRawEntry(t, h, path, event) {
			t.Fatalf("event %s: %s is not matched by Sentinel %q — the contract is wired wrong", event, r.foreign, h.Sentinel)
		}
	}
}

// entriesOf resolves h's EntriesOf, defaulting to NestedHookEntries — the
// shape every adapter wired before #1716 already produces, so leaving the
// field nil is what every existing wiring continues to do.
func entriesOf(h HookInstaller) func(map[string]interface{}, string) ([]map[string]interface{}, error) {
	if h.EntriesOf != nil {
		return h.EntriesOf
	}
	return NestedHookEntries
}

// NestedHookEntries is hookjson's own matcher-group shape:
// `hooksMap[event] = [ {"matcher": ..., "hooks": [ {...}, ... ] }, ... ]`.
// It flattens every group's inner hooks into one list, so "exactly one
// entry" (onlyEntry's own obligation) also catches a mutation that appends a
// second GROUP rather than a second entry within one — the two are
// indistinguishable once flattened, which is the point: onlyEntry does not
// need to separately police group count and per-group entry count.
func NestedHookEntries(hooksMap map[string]interface{}, event string) ([]map[string]interface{}, error) {
	groups, ok := hooksMap[event].([]interface{})
	if !ok {
		return nil, fmt.Errorf("missing from the settings file or not an array")
	}
	var out []map[string]interface{}
	for _, g := range groups {
		group, ok := g.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("matcher group is not an object: %v", g)
		}
		hooks, ok := group["hooks"].([]interface{})
		if !ok {
			return nil, fmt.Errorf("matcher group has no \"hooks\" array: %v", group)
		}
		for _, e := range hooks {
			entry, ok := e.(map[string]interface{})
			if !ok {
				return nil, fmt.Errorf("inner hook is not an object: %v", e)
			}
			out = append(out, entry)
		}
	}
	return out, nil
}

// FlatHookEntries is the flat shape kiro-cli's hook schema requires instead:
// `hooksMap[event] = [ {"command": ...}, ... ]` — no matcher-group wrapper at
// all, each array element itself the inner hook object.
func FlatHookEntries(hooksMap map[string]interface{}, event string) ([]map[string]interface{}, error) {
	arr, ok := hooksMap[event].([]interface{})
	if !ok {
		return nil, fmt.Errorf("missing from the settings file or not an array")
	}
	var out []map[string]interface{}
	for _, e := range arr {
		entry, ok := e.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("entry is not an object: %v", e)
		}
		out = append(out, entry)
	}
	return out, nil
}

// rawEntriesOf resolves h's ReadEntries, defaulting to a bridge built from
// readSettingsHooksMap (hookjson.ReadSettings) + entriesOf(h) (EntriesOf,
// itself defaulting to NestedHookEntries) + json.Marshal per entry — the
// path every JSON-shaped adapter (every one wired before #1718, and
// kiro-cli's EntriesOf: FlatHookEntries) satisfies without setting
// ReadEntries at all. A non-JSON adapter (TOML, or any future format)
// supplies ReadEntries directly and this bridge is never called for it.
func rawEntriesOf(h HookInstaller) func(path, event string) ([][]byte, error) {
	if h.ReadEntries != nil {
		return h.ReadEntries
	}
	return func(path, event string) ([][]byte, error) {
		hooksMap, err := readSettingsHooksMap(path)
		if err != nil {
			return nil, err
		}
		entries, err := entriesOf(h)(hooksMap, event)
		if err != nil {
			return nil, err
		}
		raw := make([][]byte, 0, len(entries))
		for _, e := range entries {
			b, err := json.Marshal(e)
			if err != nil {
				return nil, fmt.Errorf("marshal entry: %w", err)
			}
			raw = append(raw, b)
		}
		return raw, nil
	}
}

// endpointOfRaw resolves h's EndpointOfRaw, defaulting to a bridge that
// json.Unmarshals the bytes into a map and calls h.EndpointOf on it — what
// every JSON-shaped adapter already gets from EndpointOf alone.
//
// The default bridge FAILS LOUDLY (t.Fatalf) rather than returning "" when
// the entry does not unmarshal as JSON. It must: "" is not a neutral value
// for this contract's DeliveryAddressFree route — assertDeliveryCarriesNoAddress
// checks that the delivery is IDENTICAL across bind addresses and carries no
// address-shaped fragment, and "" satisfies both trivially. A non-JSON entry
// shape with no EndpointOfRaw supplied would therefore make obligation 1 pass
// having graded nothing — the exact "absence of a finding and inability to
// look must never produce the same output" failure AGENTS.md's Testing
// section names, and it very nearly shipped that way: the first version of
// this bridge returned "" and was caught only by assertDeliveryIsOurs, a
// NEIGHBOURING guard the bridge itself does not control and that obligation 1
// does not call before its own address check.
// TestEndpointOfRaw_MissingBridgeFailsLoudlyNotSilently (hook_endpoint_test.go)
// is the committed lock: it drives this function directly, with no neighbour
// in the call at all, so there is nothing else in the picture that could be
// catching it. That isolation was chosen over reproducing the original defect
// end-to-end (a real installer, run twice — once with assertDeliveryIsOurs
// intact and once disabled, to tell "something failed" from "THIS bridge
// caught it" apart) because it grades the same claim without depending on
// the rest of the contract staying wired the way it happened to be wired the
// day this was found; that end-to-end double run is recorded as this fix's
// review evidence rather than committed a second time.
func endpointOfRaw(t reporter, h HookInstaller) func(entry []byte) string {
	if h.EndpointOfRaw != nil {
		return h.EndpointOfRaw
	}
	return func(entry []byte) string {
		t.Helper()
		var m map[string]interface{}
		if err := json.Unmarshal(entry, &m); err != nil {
			t.Fatalf("entry %q does not unmarshal as JSON (%v) — a non-JSON entry shape must supply HookInstaller.EndpointOfRaw", entry, err)
			return "" // unreachable: t.Fatalf on *testing.T calls runtime.Goexit
		}
		return h.EndpointOf(m)
	}
}

// onlyRawEntry returns the single raw entry an event holds, via h's resolved
// ReadEntries, failing on any other count — which is the assertion, not
// incidental: an upgrade that appends a second entry (nested JSON: a second
// matcher group; flat JSON: a second array element; TOML: a second
// `[[hooks]]` block) instead of rewriting in place shows up here as a count
// of 2, regardless of shape.
func onlyRawEntry(t reporter, h HookInstaller, path, event string) []byte {
	t.Helper()
	entries, err := rawEntriesOf(h)(path, event)
	if err != nil {
		t.Fatalf("event %s: %v", event, err)
	}
	if len(entries) != 1 {
		t.Fatalf("event %s: expected exactly 1 inner hook entry (in-place upgrade, no duplicate appended), got %d", event, len(entries))
	}
	return entries[0]
}

// hasOurRawEntry reports whether ANY of an event's raw entries contains
// h.Sentinel as a byte substring, via h's resolved ReadEntries — a single,
// fully format-agnostic check that replaces hookjson.HasOurHook (which
// hardcodes the nested matcher-group traversal and inspects only "command"
// or "url" fields by name, so it cannot see a flat JSON entry and has no
// notion of a TOML block at all). Matching on raw bytes rather than a named
// field is not a weaker check adopted for convenience — it is hooktoml's OWN
// sentinel convention (#1718's audit: "findOurBlock locates our block by
// bytes.Contains over the whole rendered block's raw bytes... there is no
// index/key addressing an entry"), so this function satisfies that
// convention exactly rather than approximating it, and needs no
// adapter-supplied closure for ANY shape ReadEntries can represent.
func hasOurRawEntry(t reporter, h HookInstaller, path, event string) bool {
	t.Helper()
	entries, err := rawEntriesOf(h)(path, event)
	if err != nil {
		// Not an error here: "missing from the settings file" is exactly
		// "not found", the answer this predicate is asked for.
		return false
	}
	sentinel := []byte(h.Sentinel)
	for _, entry := range entries {
		if bytes.Contains(entry, sentinel) {
			return true
		}
	}
	return false
}

// readSettingsHooksMap reads the settings file through the same codec the
// JSON installers use and returns its top-level "hooks" object (nil when
// absent). Used only by rawEntriesOf's default JSON bridge — a non-JSON
// ReadEntries never calls this.
func readSettingsHooksMap(path string) (map[string]interface{}, error) {
	settings, err := hookjson.ReadSettings(path)
	if err != nil {
		return nil, err
	}
	hooksMap, _ := settings["hooks"].(map[string]interface{})
	return hooksMap, nil
}

package kirocli

import (
	"strings"

	"irrlicht/core/adapters/inbound/agents/hookjson"
	"irrlicht/core/domain/agent"
	"irrlicht/core/pkg/atomicfile"
	"irrlicht/core/pkg/hookbeacon"
)

// ourHookEntry builds the flat inner hook object we install for the
// currently running daemon: a beacon command (core/pkg/hookbeacon), never a
// bare curl line. kiro-cli's delivery is exec/command with the payload piped
// on stdin (issue #1716's audit), which is exactly the beacon's own input
// shape — Command() resolves the daemon's binary once, so the same argument
// #1717's gemini-cli adapter used for adopting the beacon over a curl line
// applies here unchanged: no port is ever written into the config, so the
// entire #1178 stale-port class is inexpressible rather than fixed once more.
func ourHookEntry() map[string]interface{} {
	command, _ := hookbeacon.InstalledCommand(AdapterName)
	return flatBeaconEntry(command)
}

// flatBeaconEntry is the flat hook entry for a given, already-resolved beacon
// command line — split out so hookConfig can close over a command resolved
// ONCE per entry point (see gemini-cli's beaconEntry for the same split and
// its own doc on why).
func flatBeaconEntry(command string) map[string]interface{} {
	return map[string]interface{}{"command": command}
}

// hookEntryIsCanonical reports whether a flat inner hook object matches the
// canonical beacon command for the currently running daemon.
func hookEntryIsCanonical(hook map[string]interface{}) bool {
	command, _ := hook["command"].(string)
	return hookbeacon.IsCanonical(command, AdapterName)
}

// flatHookConfig is this file's analogue of hookjson.Config, over the flat
// entry shape kiro-cli requires: Path/Sentinel/Events/Entry/IsCanonical/
// WriteFile mean exactly what they do in hookjson.Config, and the per-event
// MATCHER-GROUP wrapping is gone entirely — there is no surrounding
// {"matcher": ..., "hooks": [...]} group to build, and no per-event matcher
// concept either. Neither installed event is tool-scoped in a way we want
// narrowed at the config level: postToolUse must fire for every tool (it is
// the broad release side, mirroring gemini-cli's AfterTool), and stop is not
// a per-tool event at all. So a flat entry carries no "matcher" key at all —
// kiro-cli's own schema treats an absent matcher as "no filter" (verified
// live: the stop entry #1716's audit installed carried no matcher key and
// fired) — and this struct declares no field for one; an earlier draft did
// (MatcherFor func(event string) string, assigned matcherForEvent, which
// always returned "") and nothing ever called it.
type flatHookConfig struct {
	Path        string
	Sentinel    string
	Events      []string
	Entry       func() map[string]interface{}
	IsCanonical func(hook map[string]interface{}) bool
	WriteFile   func(path string, data []byte) error
}

// kiroHookConfig describes this adapter's flat install for a given agent
// config path, sharing the sentinel/entry/canonical logic with the beacon
// package exactly as gemini-cli's hookConfig does.
func kiroHookConfig(path string) flatHookConfig {
	return flatHookConfig{
		Path:        path,
		Sentinel:    hookbeacon.Sentinel(AdapterName),
		Events:      installedHookEvents,
		Entry:       ourHookEntry,
		IsCanonical: hookEntryIsCanonical,
		WriteFile:   atomicfile.WriteFile,
	}
}

// ensureFlatHooksInstalled merges cfg's flat hook entries into the settings
// file at cfg.Path, creating the file (as an empty document — the CALLER is
// responsible for materializing a real kiro-cli agent first; see
// EnsureHooksInstalled) if it is not already there. Returns true if the file
// was modified.
//
// Mirrors hookjson.EnsureInstalled's two reconciliations — a sentinel-bearing
// entry that is not canonical is rewritten in place, and a fresh entry is
// appended only when no sentinel-bearing entry exists for the event at all —
// over the flat shape instead of the nested one, so an entry left by a
// daemon on a different port (or naming a moved binary, #1373's
// DriftBinaryPath/DriftBinaryMissing) is upgraded rather than duplicated.
func ensureFlatHooksInstalled(cfg flatHookConfig) (bool, error) {
	settings, err := hookjson.ReadSettings(cfg.Path)
	if err != nil {
		return false, err
	}
	hooksMap := ensureFlatHooksMap(settings)

	modified := false
	for _, event := range cfg.Events {
		arr, _ := hooksMap[event].([]interface{})
		newArr, changed := reconcileFlatEvent(arr, cfg)
		if changed {
			hooksMap[event] = newArr
			modified = true
		}
	}
	if !modified {
		return false, nil
	}
	return true, hookjson.WriteSettings(cfg.Path, settings, cfg.WriteFile)
}

// uninstallFlatHooks removes cfg's flat hook entries from the settings file
// at cfg.Path, leaving every foreign entry (and every other top-level key —
// name, prompt, tools, resources, ...) untouched. Returns true if the file
// was modified.
func uninstallFlatHooks(cfg flatHookConfig) (bool, error) {
	settings, err := hookjson.ReadSettings(cfg.Path)
	if err != nil {
		return false, err
	}
	hooksMap, ok := settings["hooks"].(map[string]interface{})
	if !ok {
		return false, nil
	}

	modified := false
	for _, event := range cfg.Events {
		arr, ok := hooksMap[event].([]interface{})
		if !ok {
			continue
		}
		kept, removed := removeSentinelEntries(arr, cfg.Sentinel)
		if !removed {
			continue
		}
		modified = true
		if len(kept) == 0 {
			delete(hooksMap, event)
		} else {
			hooksMap[event] = kept
		}
	}
	if !modified {
		return false, nil
	}
	// Unlike copilot's dedicated file, this document is a full kiro-cli agent
	// config with a required schema (name, prompt, tools, ...) — an empty
	// "hooks": {} left behind is correct and expected, not the #1371 "give
	// the directory back" case, so the "hooks" key is intentionally NOT
	// deleted even when it empties out.
	return true, hookjson.WriteSettings(cfg.Path, settings, cfg.WriteFile)
}

// verifyFlatHooksInstalled reports which of cfg's flat entries are missing
// from, or stale in, the settings file at cfg.Path — without writing
// anything (issue #1372). Same reconciliation logic as
// ensureFlatHooksInstalled, so "stale" means exactly what that function would
// rewrite (TestFlatVerifyAgreesWithFlatEnsureInstalled pins the agreement).
func verifyFlatHooksInstalled(cfg flatHookConfig) (agent.HookEntryStatus, error) {
	settings, err := hookjson.ReadSettings(cfg.Path)
	if err != nil {
		return agent.HookEntryStatus{}, err
	}
	hooksMap, _ := settings["hooks"].(map[string]interface{})

	var status agent.HookEntryStatus
	for _, event := range cfg.Events {
		arr, _ := hooksMap[event].([]interface{})
		found, stale := flatEventStatus(arr, cfg)
		switch {
		case !found:
			status.Missing = append(status.Missing, event)
		case stale:
			status.Stale = append(status.Stale, event)
		}
	}
	return status, nil
}

// --- flat-entry helpers (no byte-level diffing here — see the package
// comment on why WriteSettings alone owns that) ---

func ensureFlatHooksMap(settings map[string]interface{}) map[string]interface{} {
	if h, ok := settings["hooks"].(map[string]interface{}); ok {
		return h
	}
	m := map[string]interface{}{}
	settings["hooks"] = m
	return m
}

// reconcileFlatEvent rewrites any sentinel-bearing entry in arr that is not
// canonical, and appends a fresh one when none exists. Returns the
// (possibly unchanged) array and whether it changed.
func reconcileFlatEvent(arr []interface{}, cfg flatHookConfig) ([]interface{}, bool) {
	changed := false
	found := false
	out := make([]interface{}, 0, len(arr)+1)
	for _, e := range arr {
		entry, ok := e.(map[string]interface{})
		if !ok {
			out = append(out, e)
			continue
		}
		if entryHasSentinel(entry, cfg.Sentinel) {
			found = true
			if !cfg.IsCanonical(entry) {
				entry = cfg.Entry()
				changed = true
			}
		}
		out = append(out, entry)
	}
	if !found {
		out = append(out, cfg.Entry())
		changed = true
	}
	return out, changed
}

// flatEventStatus reports whether arr already holds a sentinel-bearing entry
// (found) and, if so, whether it is stale.
func flatEventStatus(arr []interface{}, cfg flatHookConfig) (found, stale bool) {
	for _, e := range arr {
		entry, ok := e.(map[string]interface{})
		if !ok {
			continue
		}
		if entryHasSentinel(entry, cfg.Sentinel) {
			found = true
			if !cfg.IsCanonical(entry) {
				stale = true
			}
		}
	}
	return found, stale
}

// removeSentinelEntries returns arr with every sentinel-bearing entry
// dropped, and whether anything was removed.
func removeSentinelEntries(arr []interface{}, sentinel string) ([]interface{}, bool) {
	var kept []interface{}
	removed := false
	for _, e := range arr {
		entry, ok := e.(map[string]interface{})
		if ok && entryHasSentinel(entry, sentinel) {
			removed = true
			continue
		}
		kept = append(kept, e)
	}
	return kept, removed
}

// entryHasSentinel reports whether a flat hook entry's command names our
// sentinel. Only "command" — kiro-cli's hook entries have no "url" field, so
// there is no second delivery shape to check the way hookjson's
// entryIsSentinel checks both for claudecode's http/curl migration.
func entryHasSentinel(entry map[string]interface{}, sentinel string) bool {
	v, _ := entry["command"].(string)
	return strings.Contains(v, sentinel)
}

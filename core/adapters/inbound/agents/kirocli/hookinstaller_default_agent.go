package kirocli

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	"irrlicht/core/adapters/inbound/agents/hookjson"
	"irrlicht/core/pkg/atomicfile"
)

// kiroBuiltinDefaultAgent is the name kiro-cli's own `agent list` shows for
// the built-in default agent a fresh install runs with no config on disk —
// verified live to be usable as an `agent create --from` source and as an
// `agent set-default` target (restorePriorDefaultAgent uses the latter).
const kiroBuiltinDefaultAgent = "kiro_default"

// defaultAgentSettingsKey is the settings/cli.json key kiro-cli reads to pick
// which agent `kiro-cli chat` launches with no --agent flag.
const defaultAgentSettingsKey = "chat.defaultAgent"

// priorDefaultStateFilename is irrlicht's own record of what
// chat.defaultAgent held before this adapter first changed it, so uninstall
// can restore it rather than assuming kiro_default (which would silently
// discard a user's own prior choice). Deliberately NOT inside agents/ — that
// directory's *.json files are kiro-cli agent configs subject to its
// deny_unknown_fields schema, and this document is not one.
const priorDefaultStateFilename = ".irrlicht-prior-default.json"

// ensureDefaultAgent points chat.defaultAgent at the irrlicht agent,
// recording whatever it held before (once — see recordPriorDefaultAgentOnce)
// so UninstallHooks can restore it. A no-op, reported as unmodified, when
// irrlicht is already the default.
func ensureDefaultAgent(ctx context.Context) (bool, error) {
	settingsPath, err := kiroSettingsPath()
	if err != nil {
		return false, err
	}
	settings, err := hookjson.ReadSettings(settingsPath)
	if err != nil {
		return false, err
	}
	current, _ := settings[defaultAgentSettingsKey].(string)
	if current == irrlichtAgentName {
		return false, nil
	}
	if err := recordPriorDefaultAgentOnce(current); err != nil {
		return false, err
	}
	if err := kiroAgentSetDefault(ctx, irrlichtAgentName); err != nil {
		return false, err
	}
	return true, nil
}

// priorDefaultState is the sidecar irrlicht owns to remember what
// chat.defaultAgent held before this adapter's first grant.
type priorDefaultState struct {
	// PriorDefaultAgent is the value chat.defaultAgent held. Empty means the
	// key was absent — the user was running the built-in default with no
	// explicit choice on record.
	PriorDefaultAgent string `json:"prior_default_agent"`
}

// recordPriorDefaultAgentOnce persists prior into the sidecar state file,
// but only if nothing is recorded yet. Never overwrites an existing record:
// a later EnsureHooksInstalled call (a daemon restart while already granted,
// say) must not clobber the TRUE original value with whatever
// chat.defaultAgent happens to hold on that later call — which, once we are
// installed, is "irrlicht" itself.
func recordPriorDefaultAgentOnce(prior string) error {
	path, err := priorDefaultStatePath()
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(path); statErr == nil {
		return nil
	}
	data, err := json.Marshal(priorDefaultState{PriorDefaultAgent: prior})
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, data)
}

// restorePriorDefaultAgent points chat.defaultAgent back at whatever it held
// before this adapter's first grant, and removes the sidecar record. Reports
// whether it changed anything.
//
// Two guards keep this from doing the wrong thing on an unusual sequence:
// nothing to restore (we never changed it — a granted-but-never-applied
// permission, or an install that failed before reaching ensureDefaultAgent)
// is a no-op, and chat.defaultAgent no longer being "irrlicht" (the user, or
// something else, already pointed it elsewhere) leaves that choice alone
// rather than overwriting it — the same "leave a foreign entry alone" rule
// every hook uninstall in this codebase follows, applied to a single-valued
// setting instead of an array of entries.
func restorePriorDefaultAgent(ctx context.Context) (bool, error) {
	statePath, err := priorDefaultStatePath()
	if err != nil {
		return false, err
	}
	data, err := os.ReadFile(statePath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var state priorDefaultState
	if err := json.Unmarshal(data, &state); err != nil {
		return false, err
	}

	settingsPath, err := kiroSettingsPath()
	if err != nil {
		return false, err
	}
	settings, err := hookjson.ReadSettings(settingsPath)
	if err != nil {
		return false, err
	}
	current, _ := settings[defaultAgentSettingsKey].(string)
	if current != irrlichtAgentName {
		_ = os.Remove(statePath)
		return false, nil
	}

	restoreTo := state.PriorDefaultAgent
	if restoreTo == "" {
		// No prior explicit choice — the built-in default was in effect.
		// kiro-cli has no "unset" verb, so its own built-in name is the
		// honest restoration.
		restoreTo = kiroBuiltinDefaultAgent
	}
	if err := kiroAgentSetDefault(ctx, restoreTo); err != nil {
		return false, err
	}
	_ = os.Remove(statePath)
	return true, nil
}

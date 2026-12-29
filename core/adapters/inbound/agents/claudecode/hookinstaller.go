// hookinstaller.go manages Claude Code hook entries in ~/.claude/settings.json
// for the irrlicht daemon. It installs PermissionRequest, PreToolUse,
// PostToolUse, PostToolUseFailure, PreCompact, Stop and Notification hooks that
// POST to the daemon's HTTP endpoint via native `type: http` delivery, and can
// remove them cleanly. (Issues #108, #307, #657, #1161, #1173.)
package claudecode

import (
	"os"
	"path/filepath"

	"irrlicht/core/adapters/inbound/agents/hookjson"
	"irrlicht/core/domain/agent"
	"irrlicht/core/pkg/atomicfile"
	"irrlicht/core/pkg/daemonaddr"
)

// HookEndpointPath is the daemon's Claude Code hook path. Host and port are
// resolved at install time from the daemon's own bind address, so a daemon on
// an alternate port installs hooks that reach it rather than whatever owns
// :7837 (issue #1178).
//
// Exported so the daemon registers its route from the same constant the
// installer writes and matches on. Since #1178 this path *is* the sentinel, so
// drift between route and installer would not 404 — it would stop recognizing
// every existing entry as ours.
const HookEndpointPath = "/api/v1/hooks/claudecode"

// hookSentinel is the substring in the hook entry (curl command or http url)
// that identifies irrlicht-managed entries. Used by both install (idempotency
// check) and uninstall, and by the delivery-form migration. It is deliberately
// port-independent: a sentinel carrying a port would stop recognizing our own
// entries the moment the daemon moves, orphaning them and appending a
// duplicate group instead of upgrading in place (#1178). As the bare endpoint
// path it is a substring of the legacy curl command, of a pre-#1178 :7837
// url, and of the current url alike.
//
// It is also a prefix of statuslineSentinel, which is harmless: hook entries
// and statusLine.command live under disjoint keys of settings.json and are
// never matched against each other.
const hookSentinel = HookEndpointPath

// hookEndpointURL is the daemon endpoint the installed hook posts to. Claude
// Code delivers the hook payload as a JSON POST body directly to this URL via
// its native `type: http` hook — no shell, no curl (issue #1161). Removing the
// curl dependency means hook delivery no longer silently no-ops when curl is
// missing from PATH, which was the failure mode the OpenToolStalled transcript
// fallback (#488) exists to cover; that fallback is retained (it still covers a
// down/unreachable daemon), but its primary trigger is now gone.
func hookEndpointURL() string {
	return daemonaddr.LocalURL(HookEndpointPath)
}

// hookTimeoutSeconds bounds how long Claude Code waits on the daemon before
// giving up on a hook delivery. The daemon's handler is near-instant (an
// in-memory map write plus a channel send) and a down daemon fails the
// connection immediately, so this is only a safety ceiling against a wedged
// daemon — well below Claude Code's 600s default so a hook can never stall a
// turn.
const hookTimeoutSeconds = 5

// installedHookEvents are the Claude Code hook events we install handlers for.
var installedHookEvents = []string{
	HookPermissionRequest,
	HookPreToolUse,
	HookPostToolUse,
	HookPostToolUseFailure,
	HookPreCompact,
	HookStop,
	HookNotification,
}

// ourHookEntry builds the inner hook object we install: native `type: http`
// delivery straight to the daemon (issue #1161), no shell wrapper. Claude Code
// POSTs the hook payload as a JSON body to url and treats a 2xx with no body as
// "no decision" — exactly the daemon's behaviour.
func ourHookEntry() map[string]interface{} {
	return map[string]interface{}{
		"type":    "http",
		"url":     hookEndpointURL(),
		"timeout": hookTimeoutSeconds,
	}
}

// hookConfig describes this adapter's install to the shared hookjson
// machinery (issue #1179): which file to merge into, which sentinel marks our
// entries, which events get installed with which matcher, and what the
// canonical inner entry looks like. Everything the two JSON-hook adapters have
// in common — the merge, idempotency, in-place upgrade and removal logic —
// lives there; everything Claude-Code-specific stays here.
func hookConfig(path string) hookjson.Config {
	return hookjson.Config{
		Path:        path,
		Sentinel:    hookSentinel,
		Events:      installedHookEvents,
		MatcherFor:  matcherForEvent,
		Entry:       ourHookEntry,
		IsCanonical: hookEntryIsCanonical,
		WriteFile:   atomicfile.WriteFile,
	}
}

// EnsureHooksInstalled adds irrlicht hook entries to ~/.claude/settings.json
// if they are not already present. Creates the file if it doesn't exist.
// Returns true if the file was modified, false if hooks were already installed.
func EnsureHooksInstalled() (bool, error) {
	path, err := claudeSettingsPath()
	if err != nil {
		return false, err
	}
	return hookjson.EnsureInstalled(hookConfig(path))
}

// VerifyHooksInstalled reports which of our entries are missing from, or stale
// in, ~/.claude/settings.json — without writing anything (issue #1372).
//
// Same hookConfig as the installer, so "stale" here means exactly what
// EnsureHooksInstalled would rewrite, including an entry left pointing at a
// port this daemon is not listening on.
func VerifyHooksInstalled() (agent.HookEntryStatus, error) {
	path, err := claudeSettingsPath()
	if err != nil {
		return agent.HookEntryStatus{}, err
	}
	return hookjson.Verify(hookConfig(path))
}

// UninstallHooks removes irrlicht hook entries from ~/.claude/settings.json.
// Returns true if the file was modified, false if no hooks were found.
func UninstallHooks() (bool, error) {
	path, err := claudeSettingsPath()
	if err != nil {
		return false, err
	}
	return hookjson.Uninstall(hookConfig(path))
}

// --- helpers ---

func claudeSettingsPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude", "settings.json"), nil
}

// readClaudeSettings / writeClaudeSettings are thin adapters onto the shared
// codec so the statusline installer, which merges into the same settings.json,
// keeps reading and writing it exactly the way the hook installer does.
func readClaudeSettings(path string) (map[string]interface{}, error) {
	return hookjson.ReadSettings(path)
}

func writeClaudeSettings(path string, settings map[string]interface{}) error {
	return hookjson.WriteSettings(path, settings, atomicfile.WriteFile)
}

// hookEntryIsCanonical reports whether an inner hook object is already in the
// current native-http form: type "http", our endpoint url, and no leftover
// legacy `command` key. The timeout value is deliberately not part of the
// identity check, so tuning hookTimeoutSeconds never forces a churny rewrite of
// every existing install.
//
// The url comparison is against the *currently resolved* endpoint, so an entry
// left behind by a daemon on a different port reads as stale and is rewritten
// in place by upgradeStaleHookDelivery (#1178).
func hookEntryIsCanonical(hook map[string]interface{}) bool {
	if _, hasCmd := hook["command"]; hasCmd {
		return false
	}
	t, _ := hook["type"].(string)
	u, _ := hook["url"].(string)
	return t == "http" && u == hookEndpointURL()
}

package kirocli

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"irrlicht/core/adapters/inbound/agents/agentpaths"
)

// kiroAgentsDirName is the KIRO_HOME-relative directory holding per-agent
// config files, one JSON document per agent.
const kiroAgentsDirName = "agents"

// kiroSettingsDirName and kiroSettingsFilename locate kiro-cli's own
// general-purpose CLI settings file, the one chat.defaultAgent lives in.
const (
	kiroSettingsDirName  = "settings"
	kiroSettingsFilename = "cli.json"
)

// displayAgentConfigPath is the consent copy's home-relative spelling of the
// file this permission's Writes.Path resolves absolutely (agent.go).
const displayAgentConfigPath = "~/.kiro/agents/irrlicht.json"

// --- path resolution ---

// kiroHome resolves the absolute Kiro CLI config directory: $KIRO_HOME when
// that override is set and absolute, else $HOME/.kiro. Composed from
// agentpaths for the same reason copilot's copilotHome is: a hand-rolled
// override read is how a relative env value silently gets ignored by one
// caller and honored by another.
func kiroHome() (string, error) {
	return agentpaths.AbsRoot(agentpaths.FromEnv("kirocli", kiroHomeEnvVar, defaultKiroHomeDirName))
}

// defaultKiroHomeDirName is the $HOME-relative Kiro CLI config directory —
// the parent of sessions/cli (adapter.go's defaultRootDir), agents/ and
// settings/.
const defaultKiroHomeDirName = ".kiro"

// irrlichtAgentConfigPath is the agent config file this permission's
// Writes.Path resolves — the file the hook entries actually live in.
func irrlichtAgentConfigPath() (string, error) {
	home, err := kiroHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, kiroAgentsDirName, irrlichtAgentName+".json"), nil
}

// kiroSettingsPath is kiro-cli's own general CLI settings file — where
// chat.defaultAgent lives.
func kiroSettingsPath() (string, error) {
	home, err := kiroHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, kiroSettingsDirName, kiroSettingsFilename), nil
}

// priorDefaultStatePath is irrlicht's own sidecar record, a sibling of
// agents/ and settings/ rather than a member of either — see
// priorDefaultStateFilename's doc for why it cannot live inside agents/.
func priorDefaultStatePath() (string, error) {
	home, err := kiroHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, priorDefaultStateFilename), nil
}

// kiroDataStorePath resolves kiro-cli's OWN agent-identity sqlite store — NOT
// anything irrlicht writes, and NOT under kiroHome(): kiroAgentCreateFromDefault
// / kiroAgentSetDefault (kiroctl.go) spawn the real kiro-cli binary, and that
// child process writes this file as a side effect of the platform's own
// application-data convention, a different root than everything else this
// package resolves. Measured 2026-08-22 (PR #1747's body) — present even when
// the install itself fails (not logged in), so it is a property of the binary
// launching at all, not of the install succeeding.
//
// Declared as agent.AdvisoryWrite rather than agent.ManagedUserFile.Also
// (issue #1748): only darwin has been observed, so a non-darwin OS returns an
// error here rather than guess — an AdvisoryWrite's own contract (see its doc)
// is that a resolution failure is tolerated by every consumer, unlike Path/
// Also, which must always resolve.
func kiroDataStorePath() (string, error) {
	if runtime.GOOS != "darwin" {
		return "", fmt.Errorf("kirocli: data store location is unverified on %s (#1748)", runtime.GOOS)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "Application Support", "kiro-cli", "data.sqlite3"), nil
}

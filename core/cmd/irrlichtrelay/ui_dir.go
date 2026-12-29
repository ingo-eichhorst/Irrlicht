package main

import (
	"os"
	"path/filepath"
)

// resolveUIDir locates the dashboard's index.html, mirroring irrlichd's search
// order so the relay serves the same three-file dashboard in dev and packaged
// installs: env override → app bundle Resources → daemon curl-install dir →
// walk up from the executable to the repo root for platforms/web/.
func resolveUIDir() string {
	exe, _ := os.Executable()
	home, _ := os.UserHomeDir()
	return resolveUIDirFor(os.Getenv(envUIDir), exe, home)
}

// hasIndexHTML reports whether dir contains an index.html.
func hasIndexHTML(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, "index.html")) // #nosec G703 -- dir comes from the UI-dir env override, the executable's location or $HOME (resolveUIDir), never request input
	return err == nil
}

// repoWebDir returns repoRoot's platforms/web when it has an index.html, else
// "" — the repo root was found, but there's no UI inside it, so callers must
// not keep walking further up past it.
func repoWebDir(repoRoot string) string {
	if cand := filepath.Join(repoRoot, "platforms", "web"); hasIndexHTML(cand) {
		return cand
	}
	return ""
}

// walkUpForRepoWeb walks up from exe's directory (up to 8 levels) looking for
// the repo root (a directory containing .git), and returns its platforms/web
// if it has an index.html. Returns "" when exe is empty, no repo root is
// found within the walk, or the repo root has no UI.
func walkUpForRepoWeb(exe string) string {
	if exe == "" {
		return ""
	}
	dir := filepath.Dir(exe)
	for range 8 {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return repoWebDir(dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
	return ""
}

func resolveUIDirFor(env, exe, home string) string {
	if hasIndexHTML(env) {
		return env
	}
	if exe != "" {
		if cand := filepath.Join(filepath.Dir(exe), "..", "Resources", "web"); hasIndexHTML(cand) {
			return cand
		}
	}
	if home != "" {
		if cand := filepath.Join(home, ".local", "share", "irrlicht", "web"); hasIndexHTML(cand) {
			return cand
		}
	}
	if cand := walkUpForRepoWeb(exe); cand != "" {
		return cand
	}
	return ""
}

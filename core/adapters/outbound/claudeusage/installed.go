package claudeusage

import (
	"errors"
	"os"
	"path/filepath"

	"irrlicht/core/pkg/pathutil"
)

// errNoClaude is InstalledClaude's answer when claude is in none of the folders.
var errNoClaude = errors.New("claude is in none of the places Irrlicht looks for it")

// installerFolder is where Claude Code's own installer puts it, below the home folder.
const installerFolder = ".local/bin"

// InstalledClaude finds claude in the system folders pathutil trusts, and then in the
// folder of Claude Code's own installer. It never searches PATH: a program found
// there would be run on the word of whoever set PATH.
//
// Only the daemon's wiring may name this function, because a Program that has it runs
// the real claude (TestInstalledClaude_OnlyTheDaemonsWiringNamesIt).
func InstalledClaude() (string, error) {
	if path, err := pathutil.Resolve("claude"); err == nil {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errNoClaude
	}
	path := filepath.Join(home, installerFolder, "claude")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", errNoClaude
	}
	return path, nil
}

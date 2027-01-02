package codexresets

import (
	"errors"

	"irrlicht/core/adapters/outbound/agentcli"
)

// errNoCodex is InstalledCodex's answer when codex is in none of the folders.
var errNoCodex = errors.New("codexresets: codex is in none of the places Irrlicht looks for it")

// installerFolder is where Codex's own installer puts it, below the home folder:
// BIN_DIR in scripts/install/install.sh of openai/codex at rust-v0.180.0.
const installerFolder = ".local/bin"

// InstalledCodex finds codex where agentcli.Find looks: in the system folders, which
// Homebrew's and npm's are among, and then in the folder of Codex's own installer,
// never in PATH.
//
// Only the daemon's wiring may name this function, because a Program that has it
// runs the real codex (TestInstalledCodex_OnlyTheDaemonsWiringNamesIt).
func InstalledCodex() (string, error) {
	path, err := agentcli.Find("codex", installerFolder)
	if err != nil {
		return "", errNoCodex
	}
	return path, nil
}

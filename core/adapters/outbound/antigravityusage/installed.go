package antigravityusage

import (
	"errors"

	"irrlicht/core/adapters/outbound/agentcli"
)

// errNoAgy is InstalledAgy's answer when agy is in none of the folders.
var errNoAgy = errors.New("antigravityusage: agy is in none of the places Irrlicht looks for it")

// installerFolder is where agy's own installer puts it, below the home folder:
// TARGET_DIR in https://antigravity.google/cli/install.sh, read on 2027-01-01.
const installerFolder = ".local/bin"

// InstalledAgy finds agy where agentcli.Find looks: in the system folders, and then
// in the folder of agy's own installer, never in PATH.
//
// Only the daemon's wiring may name this function, because a Program that has it
// runs the real agy (TestInstalledAgy_OnlyTheDaemonsWiringNamesIt).
func InstalledAgy() (string, error) {
	path, err := agentcli.Find("agy", installerFolder)
	if err != nil {
		return "", errNoAgy
	}
	return path, nil
}

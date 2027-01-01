package antigravityusage

import (
	"errors"
	"os"
	"path/filepath"

	"irrlicht/core/pkg/pathutil"
)

// errNoAgy is InstalledAgy's answer when agy is in none of the folders.
var errNoAgy = errors.New("antigravityusage: agy is in none of the places Irrlicht looks for it")

// installerFolder is where agy's own installer puts it, below the home folder:
// TARGET_DIR in https://antigravity.google/cli/install.sh, read on 2027-01-01.
const installerFolder = ".local/bin"

// InstalledAgy finds agy in the system folders pathutil trusts, and then in the
// folder of agy's own installer. It never searches PATH: a program found there
// would be run on the word of whoever set PATH.
//
// Only the daemon's wiring may name this function, because a Program that has it
// runs the real agy (TestInstalledAgy_OnlyTheDaemonsWiringNamesIt).
func InstalledAgy() (string, error) {
	if path, err := pathutil.Resolve("agy"); err == nil {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errNoAgy
	}
	path := filepath.Join(home, installerFolder, "agy")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", errNoAgy
	}
	return path, nil
}

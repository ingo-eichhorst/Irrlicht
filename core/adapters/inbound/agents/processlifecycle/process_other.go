//go:build !darwin && !linux

package processlifecycle

import (
	"context"
	"fmt"
	"runtime"
	"time"

	"irrlicht/core/ports/outbound"
)

// stubObserver is the placeholder process observer for platforms without a
// native mechanism yet (e.g. Windows, until process_windows.go lands).
// Discovery returns nothing, so no sessions are observed via the process
// scanner — but the package compiles and the daemon boots. Env reading has
// no implementation here either (readProcessEnv, osutil_other.go, always
// refuses), so EnvOf reports the same "unsupported" error CWDOf does rather
// than a silent empty map.
type stubObserver struct{}

func newObserver() outbound.ProcessObserver { return stubObserver{} }

func (stubObserver) ParentPIDOf(context.Context, int) (int, error) {
	return 0, fmt.Errorf("process ancestry unsupported on %s", runtime.GOOS)
}

func (stubObserver) FindByName(string) ([]int, error)    { return nil, nil }
func (stubObserver) FindByCmdline(string) ([]int, error) { return nil, nil }
func (stubObserver) ArgvOf(int) ([]string, error)        { return nil, nil }

func (stubObserver) StartedAt(pid int) (time.Time, error) {
	return time.Time{}, fmt.Errorf("process observation unsupported on %s", runtime.GOOS)
}

func (stubObserver) CWDOf(pid int) (string, error) {
	return "", fmt.Errorf("process observation unsupported on %s", runtime.GOOS)
}

func (stubObserver) WriterOf(string) (int, error) { return 0, nil }

// HoldsForWriting cannot look on this platform, and says so: per the port
// contract, (false, nil) would mean "looked, and pid does not hold it". The
// one exception is the contract's own: a non-positive pid or an empty path
// names nothing that could hold a file, on any platform.
func (stubObserver) HoldsForWriting(pid int, path string) (bool, error) {
	if pid <= 0 || path == "" {
		return false, nil
	}
	return false, fmt.Errorf("process observation unsupported on %s", runtime.GOOS)
}

func (stubObserver) EnvOf(pid int, keys map[string]struct{}) (map[string]string, error) {
	return readProcessEnv(pid, keys)
}

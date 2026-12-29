// Command irrlichtrelay is the standalone relay server: daemons push their
// session events to it over a WebSocket, and it fans them out to connected
// macOS/web clients while re-serving the dashboard and the daemon's HTTP API
// (/api/v1/sessions, /api/v1/agents, /api/v1/version) from an in-memory cache.
//
// v0 is deliberately thin: single node, in-memory only, no auth, no TLS, no
// persistence. State is rebuilt from each daemon's reconnect daemon_snapshot.
// See docs/relay-protocol.md.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Version is injected at build time via -ldflags "-X main.Version=x.y.z".
var Version = "dev"

// dataDirFlagName names the state directory on serve, token and enroll alike.
const dataDirFlagName = "data-dir"

func main() {
	args := os.Args[1:]
	if len(args) > 0 && (args[0] == "--version" || args[0] == "-v") {
		fmt.Printf("irrlichtrelay version %s\n", Version)
		fmt.Printf("Built with %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
		return
	}
	// Subcommand dispatch: `serve` (the default when the first arg is a flag or
	// absent) runs the relay; `token issue|list|revoke` manages the bearer-token
	// store. Anything else is an error.
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		runServe(args)
	case "token":
		runToken(args)
	case "enroll":
		runEnroll(args)
	default:
		fmt.Fprintf(os.Stderr, "irrlichtrelay: unknown command %q (want serve|token|enroll)\n", cmd)
		os.Exit(2)
	}
}

// dataDir is the relay's per-user state directory, mirroring irrlichd's: the
// IRRLICHT_HOME override, else ~/.local/share/irrlicht. It holds the hashed
// tokens file when --auth tokens-file is given without an explicit path.
func dataDir() string {
	if v := os.Getenv("IRRLICHT_HOME"); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		return "/tmp/irrlicht"
	}
	return filepath.Join(home, ".local", "share", "irrlicht")
}

// resolveDataDir returns flagVal, falling back to dataDir() when unset.
func resolveDataDir(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	return dataDir()
}

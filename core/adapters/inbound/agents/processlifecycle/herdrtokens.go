// herdrtokens.go reads and writes the tokens of herdr panes (#2373): the short
// texts other programs put on a pane, and irrlicht's own.
//
// Both functions refuse a socket outside herdr's own directory. The path comes
// from the environment of an agent's process, so anyone who starts an agent can
// make it name anything.
package processlifecycle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// herdrSocketName is the name of every herdr server's control socket.
const herdrSocketName = "herdr.sock"

// HerdrTokenSource is the source irrlicht reports its tokens under.
const HerdrTokenSource = "irrlicht"

// Why HerdrPaneTokens and ReportHerdrPaneTokens did not get through, when it was
// not herdr that refused.
var (
	errNotAHerdrSocket = errors.New("not a control socket in herdr's own directory")
	errHerdrSilent     = errors.New("no answer")
)

// HerdrPaneTokens returns the tokens of every pane of the herdr server on
// socketPath, by pane id. false means that the server did not answer, which says
// nothing about its panes.
func HerdrPaneTokens(ctx context.Context, socketPath string) (map[string]map[string]string, bool) {
	if !isHerdrSocket(socketPath) {
		return nil, false
	}
	// A type of its own: herdrPane is what the pane scan decodes under another
	// permission, and that one does not cover the tokens.
	var payload struct {
		Panes []struct {
			PaneID string            `json:"pane_id"`
			Tokens map[string]string `json:"tokens"`
		} `json:"panes"`
	}
	if !herdrRequest(ctx, socketPath, herdrCall{method: "pane.list"}, &payload) {
		return nil, false
	}
	out := make(map[string]map[string]string, len(payload.Panes))
	for _, pane := range payload.Panes {
		out[pane.PaneID] = pane.Tokens
	}
	return out, true
}

// ReportHerdrPaneTokens puts tokens on a pane for ttl. An empty value removes
// the token. Herdr takes a report as a whole or refuses it as a whole.
func ReportHerdrPaneTokens(ctx context.Context, socketPath, paneID string, tokens map[string]string, ttl time.Duration) error {
	if !isHerdrSocket(socketPath) {
		return errNotAHerdrSocket
	}
	values := make(map[string]any, len(tokens))
	for name, value := range tokens {
		values[name] = value
		if value == "" {
			values[name] = nil
		}
	}
	call := herdrCall{method: "pane.report_metadata", params: map[string]any{
		"pane_id": paneID, "source": HerdrTokenSource, "tokens": values, "ttl_ms": ttl.Milliseconds(),
	}}
	var result struct{}
	ok, refusedWith := herdrExchange(ctx, socketPath, call, &result)
	switch {
	case ok:
		return nil
	case refusedWith != "":
		return errors.New("refused: " + refusedWith)
	default:
		return errHerdrSilent
	}
}

// HerdrDetected reports whether a herdr server has a socket on this machine.
func HerdrDetected() bool {
	return slices.ContainsFunc(herdrControlSockets(), isSocketFile)
}

// isHerdrSocket reports whether path is the control socket of a herdr server:
// one of the places herdr keeps them, and a socket, not a link to one.
func isHerdrSocket(path string) bool {
	path = filepath.Clean(path)
	return slices.Contains(herdrControlSockets(), path) && isSocketFile(path)
}

func isSocketFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().Type() == os.ModeSocket
}

// herdrControlSockets are the control sockets of the named herdr sessions and of
// the default one, which has its state one directory up.
func herdrControlSockets() []string {
	dir := herdrSessionsDirFn()
	if dir == "" {
		return nil
	}
	return append(herdrSocketPaths(), filepath.Join(filepath.Dir(dir), herdrSocketName))
}

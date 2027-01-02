package processlifecycle

import (
	"fmt"
	"path/filepath"
	"sync"

	"irrlicht/core/ports/outbound"
)

// herdrRefusal is one server answering with one error code.
type herdrRefusal struct {
	socketPath string
	code       string
}

// herdrRefusals holds the logger and the refusals already logged. Package-level
// with its own mutex, like rememberedHerdrPanes: herdr is asked from PID
// discovery, the liveness sweep and the hook receiver.
var herdrRefusals = struct {
	mu     sync.Mutex
	log    outbound.Logger
	logged map[herdrRefusal]bool
}{logged: map[herdrRefusal]bool{}}

// LogHerdrRefusals makes the daemon log a herdr server that answers a request
// with an error. Until #2374 such an answer left no trace, so a request every
// herdr 0.8.0 refuses looked like a process that is in no pane.
func LogHerdrRefusals(log outbound.Logger) {
	herdrRefusals.mu.Lock()
	defer herdrRefusals.mu.Unlock()
	herdrRefusals.log = log
}

// noteHerdrRefusal logs code once per server. The code is part of the key
// because pane_not_found is also what a pane that has just closed is answered
// with, and that must not use up the one line an invalid_request gets. Only
// the method and the code are logged, not the message.
func noteHerdrRefusal(socketPath, method, code string) {
	herdrRefusals.mu.Lock()
	defer herdrRefusals.mu.Unlock()
	refusal := herdrRefusal{socketPath: socketPath, code: code}
	if herdrRefusals.log == nil || herdrRefusals.logged[refusal] {
		return
	}
	herdrRefusals.logged[refusal] = true
	herdrRefusals.log.LogError("herdr", "", fmt.Sprintf(
		"herdr server %q refused %s with %q; the same answer from this server is not logged again",
		filepath.Base(filepath.Dir(socketPath)), method, code))
}

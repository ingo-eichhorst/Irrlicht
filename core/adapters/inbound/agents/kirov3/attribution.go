package kirov3

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Client names which Kiro client wrote a session in the shared V3 store.
type Client int

const (
	// ClientUnknown: no evidence yet. A session with no lease whose
	// session_start row has not been written is in this state; the real
	// kiro-cli session wrote session_start only after its first turn ended.
	ClientUnknown Client = iota
	// ClientIDE: Kiro IDE.
	ClientIDE
	// ClientCLI: kiro-cli.
	ClientCLI
	// ClientOther: evidence names a client that is neither, e.g. a lease
	// with another clientName. Never claimed by either adapter.
	ClientOther
)

// System-prompt markers carried by a session_start row's content.
//
// The client lines are what current versions write: Kiro IDE 1.7.76 and
// kiro-cli 3.14.0 end the prompt with a session block that has a line of its
// own for the client. Every session of the two looked at on 2026-12-28 has it,
// kiro-cli's with a custom agent included. The product names alone tell
// nothing apart: one sentence of the prompt names both in either client.
//
// The sentences are what older versions wrote, and the 1.7.76 IDE no longer
// does. The CLI one is observed (the real kiro-cli V3 session begins "You are
// Kiro CLI, an agentic AI software engineer that runs in the command line.").
// The IDE one is read statically from the 1.5.49 extension bundle ("You are
// Kiro, an agentic AI software engineer working inside the Kiro IDE …") and
// has not been seen in a written session.
const (
	clientLineIDE   = "\nClient: Kiro IDE\n"
	clientLineCLI   = "\nClient: Kiro CLI\n"
	promptMarkerIDE = "working inside the Kiro IDE"
	promptMarkerCLI = "You are Kiro CLI"
)

// Attributor decides which client wrote each session directory and caches
// the decision. It exists because the watcher asks on every file event: the
// lease is one small read, but the prompt fallback reads messages.jsonl, so
// a decided session must not be re-read, and an undecided one is scanned only
// from where the last scan stopped.
type Attributor struct {
	mu       sync.Mutex
	sessions map[string]*attribution
}

// attribution is the cached state for one session directory.
type attribution struct {
	// client is sticky once it is not ClientUnknown: a session keeps the
	// client it was attributed to, so a session already being shown never
	// goes dark because its lease later disappeared or changed.
	client Client
	// scanned is how many bytes of messages.jsonl the prompt scan has
	// consumed: complete lines only, so a row still being written is read
	// again in full next time.
	scanned int64
}

// NewAttributor returns an empty Attributor.
func NewAttributor() *Attributor {
	return &Attributor{sessions: make(map[string]*attribution)}
}

// Client returns the client that wrote the session in sessionDir, reading its
// lease from leaseDir. The cache is keyed by the absolute session directory,
// which already lies under the lease directory's Kiro home, so one Attributor
// serves any number of homes.
//
// The rules, in order:
//
//  1. A decided session keeps its client.
//  2. A lease with a clientName decides: kiro-ide is the IDE, kiro-cli is
//     kiro-cli, any other name is ClientOther. The lease is the primary
//     evidence, so a leased session never falls back to the prompt — a
//     non-IDE lease must not be overruled by prompt text.
//  3. Without a usable lease, the session_start row's system prompt decides
//     (clientFromPrompt). Kiro IDE removes its leases when it quits, so this
//     is all that is left for a daemon that starts later.
//  4. Otherwise the session stays ClientUnknown and is asked again on the
//     next event.
func (a *Attributor) Client(leaseDir, sessionDir string) Client {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.sessions[sessionDir]
	if st == nil {
		st = &attribution{}
		a.sessions[sessionDir] = st
	}
	if st.client != ClientUnknown {
		return st.client
	}
	if l := ReadLease(leaseDir, filepath.Base(sessionDir)); l != nil && l.ClientName != "" {
		st.client = clientFromLeaseName(l.ClientName)
		return st.client
	}
	st.client = scanForPrompt(filepath.Join(sessionDir, TranscriptFilename), &st.scanned)
	return st.client
}

// clientFromLeaseName maps a lease's clientName onto a Client.
func clientFromLeaseName(name string) Client {
	switch name {
	case ClientNameIDE:
		return ClientIDE
	case ClientNameCLI:
		return ClientCLI
	default:
		return ClientOther
	}
}

// clientFromPrompt maps a session_start row's content onto a Client, or
// ClientOther when it names neither client. The client line comes before the
// older sentences.
func clientFromPrompt(content string) Client {
	switch {
	case strings.Contains(content, clientLineIDE):
		return ClientIDE
	case strings.Contains(content, clientLineCLI):
		return ClientCLI
	case strings.Contains(content, promptMarkerIDE):
		return ClientIDE
	case strings.Contains(content, promptMarkerCLI):
		return ClientCLI
	default:
		return ClientOther
	}
}

// sessionStartNeedle is a cheap pre-filter: only a line containing it is
// decoded. A row whose JSON spells the type with other spacing still decodes
// correctly when it does contain the needle; one that does not is not a
// session_start row as Kiro writes them (compact JSON, observed).
var sessionStartNeedle = []byte(`"session_start"`)

// scanForPrompt reads transcriptPath from *offset for a session_start row
// and returns the client its prompt names, or ClientUnknown when none has
// been written yet. It advances *offset past every complete line it read.
func scanForPrompt(transcriptPath string, offset *int64) Client {
	f, err := os.Open(transcriptPath)
	if err != nil {
		return ClientUnknown
	}
	defer f.Close()
	if _, err := f.Seek(*offset, io.SeekStart); err != nil {
		return ClientUnknown
	}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			// EOF or a read error: a partial last line is not consumed, so
			// it is read again in full on the next call.
			return ClientUnknown
		}
		*offset += int64(len(line))
		if !bytes.Contains(line, sessionStartNeedle) {
			continue
		}
		var row struct {
			Payload struct {
				Type    string `json:"type"`
				Content string `json:"content"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &row) == nil && row.Payload.Type == rowSessionStart {
			return clientFromPrompt(row.Payload.Content)
		}
	}
}

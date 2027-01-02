// Package fakeherdr is a stand-in for a herdr server, for tests that send it
// the daemon's real requests over a real unix socket.
//
// The wire format is copied from a live herdr 0.8.0: newline-delimited JSON, a
// request is {"id","method","params"} and a reply is {"id","result":{...}} or
// {"id","error":{"code","message"}}. Like that server it refuses a request
// without params, whatever the method. It used to accept one, which is how the
// daemon could send a pane.list that every real 0.8.0 refuses while the tests
// stayed green (#2374).
//
// Tokens behave as that server's did on 2027-01-02 (#2373): each one expires for
// itself, a null removes one, and a report that would leave a pane with more than
// 32 is refused as a whole.
//
// The package lives under core/internal/ so production code cannot import it.
package fakeherdr

import (
	"bufio"
	"encoding/json"
	"maps"
	"net"
	"slices"
	"sync"
	"testing"
	"time"
)

// maxPaneTokens is how many tokens one pane holds.
const maxPaneTokens = 32

// Server is one herdr server. Set Panes before Listen and change them only
// through its methods afterwards.
type Server struct {
	Panes map[string]Pane // pane id -> its processes

	mu      sync.Mutex
	refuse  string
	calls   []string
	tokens  map[string]map[string]token
	ahead   time.Duration
	reports []Report
}

type token struct {
	value string
	until time.Time // zero: for good
}

// Report is one pane.report_metadata the server has had. A removed token is "".
type Report struct {
	Pane, Source string
	Tokens       map[string]string
	TTL          time.Duration
	At           time.Time
}

// Pane is one pane with the processes in it.
type Pane struct {
	CWD           string
	ForegroundCWD string
	ShellPID      int
	Foreground    []int
}

// Listen serves on socket until the test ends.
func (s *Server) Listen(t testing.TB, socket string) {
	t.Helper()
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on %s: %v", socket, err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
}

// SetForeground makes pids the foreground processes of pane; none leaves only
// its shell.
func (s *Server) SetForeground(pane string, pids ...int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.Panes[pane]
	p.Foreground = pids
	s.Panes[pane] = p
}

// SetTokens puts tokens on pane for good, as another program would. An empty
// value removes one.
func (s *Server) SetTokens(pane string, tokens map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.putTokens(pane, tokens, time.Time{})
}

// Tokens returns what pane holds now.
func (s *Server) Tokens(pane string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.liveTokens(pane)
}

// Reports returns every pane.report_metadata so far, refused ones too.
func (s *Server) Reports() []Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reports)
}

// Refuse makes the server answer every request with this error code; "" ends it.
func (s *Server) Refuse(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse = code
}

// Advance moves the server's clock on, so that a test need not wait for tokens
// to expire.
func (s *Server) Advance(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ahead += d
}

// now is the server's clock. Call it with mu held.
func (s *Server) now() time.Time { return time.Now().Add(s.ahead) }

// Calls returns how many requests for method the server has had.
func (s *Server) Calls(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, m := range s.calls {
		if m == method {
			n++
		}
	}
	return n
}

func (s *Server) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	for lines := bufio.NewScanner(conn); lines.Scan(); {
		var req struct {
			ID     string          `json:"id"`
			Method string          `json:"method"`
			Params *map[string]any `json:"params"`
		}
		if json.Unmarshal(lines.Bytes(), &req) != nil {
			return
		}
		if json.NewEncoder(conn).Encode(s.reply(req.ID, req.Method, req.Params)) != nil {
			return
		}
	}
}

// reply is one answer. The refusals of a request without params and of an
// unknown pane, their codes and the empty id of the first are what herdr 0.8.0
// answered to the same requests on 2027-01-01.
func (s *Server) reply(id, method string, params *map[string]any) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, method)
	if method == "pane.report_metadata" && params != nil {
		s.reports = append(s.reports, readReport(*params))
	}
	if s.refuse != "" {
		return refusal(id, s.refuse, "refused by the test")
	}
	if params == nil {
		return refusal("", "invalid_request", "invalid request: missing field `params` at line 1 column 34")
	}
	switch method {
	case "pane.list":
		return map[string]any{"id": id, "result": s.paneList()}
	case "pane.process_info":
		paneID, _ := (*params)["pane_id"].(string)
		if p, ok := s.Panes[paneID]; ok {
			return map[string]any{"id": id, "result": processInfo(paneID, p)}
		}
		return refusal(id, "pane_not_found", "pane not found")
	case "pane.report_metadata":
		return s.takeReport(id, s.reports[len(s.reports)-1])
	default:
		return refusal(id, "invalid_request", "invalid request: unknown method")
	}
}

func refusal(id, code, message string) map[string]any {
	return map[string]any{"id": id, "error": map[string]any{"code": code, "message": message}}
}

// paneList names the panes in the order of their ids, so that a test about
// which pane was asked first is about the code's order and not Go's map.
func (s *Server) paneList() map[string]any {
	panes := make([]map[string]any, 0, len(s.Panes))
	for _, id := range slices.Sorted(maps.Keys(s.Panes)) {
		pane := map[string]any{"pane_id": id, "cwd": s.Panes[id].CWD, "foreground_cwd": s.Panes[id].ForegroundCWD}
		if tokens := s.liveTokens(id); len(tokens) > 0 {
			pane["tokens"] = tokens
		}
		panes = append(panes, pane)
	}
	return map[string]any{"type": "pane_list", "panes": panes}
}

func processInfo(paneID string, p Pane) map[string]any {
	procs := make([]map[string]any, 0, len(p.Foreground))
	for _, pid := range p.Foreground {
		procs = append(procs, map[string]any{"pid": pid, "name": "node", "argv0": "pi"})
	}
	return map[string]any{"type": "pane_process_info", "process_info": map[string]any{
		"pane_id": paneID, "shell_pid": p.ShellPID, "foreground_processes": procs,
	}}
}

func readReport(params map[string]any) Report {
	r := Report{Tokens: map[string]string{}, At: time.Now()}
	r.Pane, _ = params["pane_id"].(string)
	r.Source, _ = params["source"].(string)
	ttl, _ := params["ttl_ms"].(float64)
	r.TTL = time.Duration(ttl) * time.Millisecond
	tokens, _ := params["tokens"].(map[string]any)
	for name, value := range tokens {
		r.Tokens[name], _ = value.(string)
	}
	return r
}

func (s *Server) takeReport(id string, r Report) map[string]any {
	if _, ok := s.Panes[r.Pane]; !ok {
		return refusal(id, "pane_not_found", "pane "+r.Pane+" not found")
	}
	after := s.liveTokens(r.Pane)
	for name, value := range r.Tokens {
		after[name] = value
		if value == "" {
			delete(after, name)
		}
	}
	if len(after) > maxPaneTokens {
		return refusal(id, "metadata_token_limit", "pane metadata may contain at most 32 tokens")
	}
	s.putTokens(r.Pane, r.Tokens, s.now().Add(r.TTL))
	return map[string]any{"id": id, "result": map[string]any{"type": "ok"}}
}

func (s *Server) putTokens(pane string, tokens map[string]string, until time.Time) {
	if s.tokens == nil {
		s.tokens = map[string]map[string]token{}
	}
	if s.tokens[pane] == nil {
		s.tokens[pane] = map[string]token{}
	}
	for name, value := range tokens {
		s.tokens[pane][name] = token{value: value, until: until}
		if value == "" {
			delete(s.tokens[pane], name)
		}
	}
}

func (s *Server) liveTokens(pane string) map[string]string {
	out := map[string]string{}
	for name, tok := range s.tokens[pane] {
		if tok.until.IsZero() || s.now().Before(tok.until) {
			out[name] = tok.value
		}
	}
	return out
}

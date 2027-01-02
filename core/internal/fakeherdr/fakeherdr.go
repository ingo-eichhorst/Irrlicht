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
)

// Server is one herdr server. Set Panes before Listen and change them only
// through its methods afterwards.
type Server struct {
	Panes map[string]Pane // pane id -> its processes

	mu     sync.Mutex
	refuse string
	calls  []string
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

// Refuse makes the server answer every request with this error code.
func (s *Server) Refuse(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse = code
}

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
		panes = append(panes, map[string]any{
			"pane_id": id, "cwd": s.Panes[id].CWD, "foreground_cwd": s.Panes[id].ForegroundCWD,
		})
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

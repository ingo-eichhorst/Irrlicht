package main

// `irrlicht-ls --herdr-access` and `--herdr-access-names` answer the actions
// `access` and `access-names` of Irrlicht's herdr plugin (#2375): what the
// sessions in a herdr pane accessed, as one schema-1 document. They choose the
// pane and its sessions as `--herdr-usage` does.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"

	"irrlicht/core/domain/access"
	"irrlicht/core/pkg/daemonaddr"
)

// exitNotAllowed is the exit code while the user has not granted the permission
// a document needs.
const exitNotAllowed = 3

// accessDoc is what the modes write: the daemon's answer, for one pane.
type accessDoc struct {
	Schema    int                      `json:"schema"`
	PaneID    string                   `json:"pane_id"`
	SampledAt string                   `json:"sampled_at"`
	Sessions  []access.SessionDocument `json:"sessions"`
	// LeftOutSessions is how many sessions, the last of the list, were left out
	// to stay within herdr's limit.
	LeftOutSessions int `json:"left_out_sessions,omitempty"`
	// Unavailable says why Sessions is empty, under "sessions".
	Unavailable map[string]string `json:"unavailable,omitempty"`
}

// herdrAccessEnv is what the modes get from outside, injected for tests.
type herdrAccessEnv struct {
	herdrUsageEnv
	accessURL string // the daemon's /api/v1/access
	names     bool
	limit     int // bytes of output
}

func defaultHerdrAccessEnv(getenv func(string) string, names bool) herdrAccessEnv {
	return herdrAccessEnv{
		herdrUsageEnv: defaultHerdrUsageEnv(getenv),
		accessURL:     daemonaddr.ClientURL("/api/v1/access"),
		names:         names,
		limit:         herdrOutputLimit,
	}
}

// accessFailure is a failure with the exit code that goes with it.
type accessFailure struct {
	code int
	error
}

// runHerdrAccess writes the document to stdout and returns the exit code. On any
// failure it writes one line to stderr and nothing to stdout: 1 when the daemon
// could not answer, 2 when the request cannot be answered as asked,
// exitNotAllowed when the user does not allow it.
func runHerdrAccess(env herdrAccessEnv, stdout, stderr io.Writer) (code int) {
	fail := func(err error) int {
		code := 1
		var f accessFailure
		if errors.As(err, &f) {
			code = f.code
		}
		msg := err.Error()
		if env.warning != "" && code == 1 {
			msg += " (" + env.warning + ")"
		}
		fmt.Fprintf(stderr, "irrlicht-ls --herdr-access: %s\n", oneLine(msg))
		return code
	}
	defer func() {
		if r := recover(); r != nil {
			code = fail(fmt.Errorf("internal error: %v", r))
		}
	}()
	doc, err := accessDocument(env)
	if err != nil {
		return fail(err)
	}
	cut := accessCut(doc)
	out, err := fitted(env.limit, len(cut)+len(doc.Sessions), func(n int) any { return doc.without(cut, n) })
	if err != nil {
		return fail(err)
	}
	if _, err := stdout.Write(out); err != nil {
		return 1
	}
	return 0
}

func accessDocument(env herdrAccessEnv) (accessDoc, error) {
	if env.paneID == "" {
		return accessDoc{}, accessFailure{2, errors.New("HERDR_PANE_ID is not set; herdr sets it for a plugin action")}
	}
	all, finished, err := fetchSessions(env.herdrUsageEnv)
	if err != nil {
		return accessDoc{}, err
	}
	running, ended, err := sessionsOfPane(all, finished, paneRequest{paneID: env.paneID, socketPath: env.socketPath})
	if err != nil {
		return accessDoc{}, accessFailure{2, err}
	}
	var ids []string
	childrenOf := childrenIndex(all)
	for _, root := range append(running, ended...) {
		if root.SessionID == "" {
			continue
		}
		ids = append(ids, root.SessionID)
		for _, child := range descendants(root, childrenOf) {
			ids = append(ids, child.SessionID)
		}
	}
	answer, err := fetchAccess(env, ids)
	if err != nil {
		return accessDoc{}, err
	}
	doc := accessDoc{Schema: access.DocumentSchema, PaneID: env.paneID, SampledAt: answer.SampledAt, Sessions: answer.Sessions}
	if len(doc.Sessions) == 0 {
		doc.Sessions = []access.SessionDocument{}
		doc.SampledAt = rfc3339(env.now().Unix())
		doc.Unavailable = map[string]string{"sessions": noSessionReason(ended)}
	}
	return doc, nil
}

// fetchAccess asks the daemon about sessions. Without any it still asks, because
// whether the user allows it is the first thing to answer.
func fetchAccess(env herdrAccessEnv, ids []string) (doc access.Document, err error) {
	query := url.Values{"session": ids}
	if env.names {
		query.Set("names", "1")
	}
	// #nosec G107 -- the URL is the local daemon's, from daemonaddr.ClientURL.
	resp, err := env.client.Get(env.accessURL + "?" + query.Encode()) //nolint:noctx
	if err != nil {
		return doc, fmt.Errorf("daemon unreachable at %s: %v", env.accessURL, errors.Unwrap(err))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusForbidden:
		reason, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return doc, accessFailure{exitNotAllowed, errors.New(string(reason))}
	case resp.StatusCode == http.StatusBadRequest && len(ids) == 0:
		return doc, nil
	case resp.StatusCode == http.StatusNotFound:
		return doc, fmt.Errorf("the Irrlicht daemon at %s is older than this command", env.accessURL)
	default:
		return doc, fmt.Errorf("daemon at %s answered %s", env.accessURL, resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return doc, fmt.Errorf("unreadable answer from daemon at %s: %v", env.accessURL, err)
	}
	if doc.Schema != access.DocumentSchema {
		return doc, fmt.Errorf("daemon at %s answered with schema %d, want %d", env.accessURL, doc.Schema, access.DocumentSchema)
	}
	return doc, nil
}

// accessCut is the session of each target in doc, in the order in which the
// targets are left out: the one used longest ago first. A session lists its
// targets newest first, so what it loses is always the end of its list.
func accessCut(doc accessDoc) []int {
	type entry struct {
		session int
		lastAt  string
	}
	var all []entry
	for i, s := range doc.Sessions {
		for _, t := range slices.Backward(s.Targets) {
			all = append(all, entry{i, t.LastAt})
		}
	}
	slices.SortStableFunc(all, func(a, b entry) int {
		switch {
		case a.lastAt < b.lastAt:
			return -1
		case a.lastAt > b.lastAt:
			return 1
		}
		return 0
	})
	cut := make([]int, len(all))
	for i, e := range all {
		cut[i] = e.session
	}
	return cut
}

// without is doc without n entries: the targets in the order of cut, then the
// sessions from the end. It says how many those are.
func (doc accessDoc) without(cut []int, n int) accessDoc {
	targets := min(n, len(cut))
	doc.LeftOutSessions = n - targets
	doc.Sessions = slices.Clone(doc.Sessions[:len(doc.Sessions)-doc.LeftOutSessions])
	for _, i := range cut[:targets] {
		if i < len(doc.Sessions) {
			s := &doc.Sessions[i]
			s.Targets = s.Targets[:len(s.Targets)-1]
			s.LeftOut++
		}
	}
	return doc
}

package main

// `irrlicht-ls --herdr-accounts` answers the `accounts` action of Irrlicht's
// herdr plugin (#2374): the limits of every account Irrlicht knows, as one
// schema-1 document. Unlike `usage` it is not about a pane.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/daemonaddr"
)

// exitNotAllowed is the exit code while the user has not granted the permission
// the accounts document needs.
const exitNotAllowed = 3

// herdrAccountsEnv is what the mode gets from outside, injected for tests.
type herdrAccountsEnv struct {
	url     string // the daemon's /api/v1/accounts
	warning string // daemonaddr.ClientConfigWarning, folded into an error line
	client  *http.Client
	limit   int // bytes of output
}

func defaultHerdrAccountsEnv() herdrAccountsEnv {
	return herdrAccountsEnv{
		url:     daemonaddr.ClientURL("/api/v1/accounts"),
		warning: daemonaddr.ClientConfigWarning(),
		client:  &http.Client{Timeout: herdrUsageTimeout},
		limit:   herdrOutputLimit,
	}
}

// runHerdrAccounts writes the document to stdout and returns the exit code. On
// any failure it writes one line to stderr and nothing to stdout: 1 when the
// daemon could not answer, exitNotAllowed when it may not.
func runHerdrAccounts(env herdrAccountsEnv, stdout, stderr io.Writer) (code int) {
	fail := func(code int, err error) int {
		fmt.Fprintf(stderr, "irrlicht-ls --herdr-accounts: %s\n", oneLine(err.Error()))
		return code
	}
	defer func() {
		if r := recover(); r != nil {
			code = fail(1, fmt.Errorf("internal error: %v", r))
		}
	}()
	doc, code, err := fetchAccounts(env)
	if err != nil {
		if env.warning != "" {
			err = fmt.Errorf("%w (%s)", err, env.warning)
		}
		return fail(code, err)
	}
	cut := accountsCut(doc)
	out, err := fitted(env.limit, len(cut)+len(doc.Accounts), func(n int) any { return withoutEntries(doc, cut, n) })
	if err != nil {
		return fail(1, err)
	}
	if _, err := stdout.Write(out); err != nil {
		return 1
	}
	return 0
}

// fetchAccounts asks the daemon. code is the exit code that goes with err.
func fetchAccounts(env herdrAccountsEnv) (doc session.AccountsDocument, code int, err error) {
	// #nosec G107 -- the URL is the local daemon's, from daemonaddr.ClientURL.
	resp, err := env.client.Get(env.url) //nolint:noctx
	if err != nil {
		return doc, 1, fmt.Errorf("daemon unreachable at %s: %v", env.url, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden:
		reason, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return doc, exitNotAllowed, fmt.Errorf("%s", reason)
	case http.StatusNotFound:
		return doc, 1, fmt.Errorf("the Irrlicht daemon at %s is older than this command", env.url)
	default:
		return doc, 1, fmt.Errorf("daemon at %s answered %s", env.url, resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return doc, 1, fmt.Errorf("unreadable answer from daemon at %s: %v", env.url, err)
	}
	if doc.Schema != session.AccountsSchema {
		return doc, 1, fmt.Errorf("daemon at %s answered with schema %d, want %d", env.url, doc.Schema, session.AccountsSchema)
	}
	return doc, 0, nil
}

// windowAt is where a window is in a document.
type windowAt struct{ account, window int }

// accountsCut is the window of each session in doc, in the order in which the
// sessions are left out: fewest points first. A window lists its sessions most
// points first, so what it loses is always the end of its list.
func accountsCut(doc session.AccountsDocument) []windowAt {
	type entry struct {
		at     windowAt
		points float64
	}
	var all []entry
	for a := range doc.Accounts {
		for w, window := range doc.Accounts[a].Windows {
			for _, s := range window.Sessions {
				all = append(all, entry{windowAt{a, w}, s.Points})
			}
		}
	}
	slices.SortStableFunc(all, func(x, y entry) int { return cmp.Compare(x.points, y.points) })
	cut := make([]windowAt, len(all))
	for i, e := range all {
		cut[i] = e.at
	}
	return cut
}

// withoutEntries is doc without n entries: the sessions in the order of cut, then
// the accounts from the end. It says how many those are, and for a window also how
// many points they have.
func withoutEntries(doc session.AccountsDocument, cut []windowAt, n int) session.AccountsDocument {
	if n == 0 {
		return doc
	}
	sessions := min(n, len(cut))
	drop := map[windowAt]int{}
	for _, at := range cut[:sessions] {
		drop[at]++
	}
	left := session.LeftOut{Accounts: n - sessions}
	doc.Accounts = slices.Clone(doc.Accounts[:len(doc.Accounts)-left.Accounts])
	for a := range doc.Accounts {
		windows := slices.Clone(doc.Accounts[a].Windows)
		for w := range windows {
			lost := drop[windowAt{a, w}]
			leaveOutLast(&windows[w], lost)
			left.Sessions += lost
		}
		doc.Accounts[a].Windows = windows
	}
	doc.Shortened = &left
	return doc
}

// leaveOutLast removes the last n sessions of w and sums them up.
func leaveOutLast(w *session.AccountWindow, n int) {
	if n == 0 {
		return
	}
	keep, points := len(w.Sessions)-n, 0.0
	for _, s := range w.Sessions[keep:] {
		points += s.Points
	}
	w.Sessions, w.LeftOut = w.Sessions[:keep], &session.WindowLeftOut{Sessions: n, Points: session.RoundPoints(points)}
}

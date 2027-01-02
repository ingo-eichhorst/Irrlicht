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
	out, err := fitted(env.limit, len(cut), func(n int) any { return withoutEntries(doc, cut[:n]) })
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

// accountsEntry is one entry that can be left out: a session of a window, or a
// whole account when window is -1.
type accountsEntry struct{ account, window, session int }

// accountsCut are the entries of doc in the order in which they are left out:
// the sessions, fewest points first, then the accounts from the end.
func accountsCut(doc session.AccountsDocument) []accountsEntry {
	var cut []accountsEntry
	for a := range doc.Accounts {
		for w := range doc.Accounts[a].Windows {
			for s := range doc.Accounts[a].Windows[w].Sessions {
				cut = append(cut, accountsEntry{a, w, s})
			}
		}
	}
	points := func(e accountsEntry) float64 {
		return doc.Accounts[e.account].Windows[e.window].Sessions[e.session].Points
	}
	slices.SortStableFunc(cut, func(x, y accountsEntry) int { return cmp.Compare(points(x), points(y)) })
	for a := len(doc.Accounts) - 1; a >= 0; a-- {
		cut = append(cut, accountsEntry{account: a, window: -1})
	}
	return cut
}

// withoutEntries is doc without the entries in cut. It says how many those are,
// and for a window also how many points they have.
func withoutEntries(doc session.AccountsDocument, cut []accountsEntry) session.AccountsDocument {
	if len(cut) == 0 {
		return doc
	}
	gone := make(map[accountsEntry]bool, len(cut))
	for _, e := range cut {
		gone[e] = true
	}
	doc.Shortened = &session.LeftOut{}
	accounts := []session.AccountLimits{}
	for a, account := range doc.Accounts {
		if gone[accountsEntry{account: a, window: -1}] {
			doc.Shortened.Accounts++
			continue
		}
		account.Windows = slices.Clone(account.Windows)
		for w := range account.Windows {
			doc.Shortened.Sessions += leaveOutSessions(&account.Windows[w], func(s int) bool { return gone[accountsEntry{a, w, s}] })
		}
		accounts = append(accounts, account)
	}
	doc.Accounts = accounts
	return doc
}

// leaveOutSessions removes the sessions of w that gone names and returns how
// many there were.
func leaveOutSessions(w *session.AccountWindow, gone func(s int) bool) int {
	left := session.WindowLeftOut{}
	kept := make([]session.WindowSession, 0, len(w.Sessions))
	for s, entry := range w.Sessions {
		if gone(s) {
			left.Sessions++
			left.Points += entry.Points
		} else {
			kept = append(kept, entry)
		}
	}
	if left.Sessions > 0 {
		left.Points = session.RoundPoints(left.Points)
		w.Sessions, w.LeftOut = kept, &left
	}
	return left.Sessions
}

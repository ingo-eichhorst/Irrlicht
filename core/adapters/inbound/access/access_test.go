package access

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"irrlicht/core/application/services"
	"irrlicht/core/domain/access"
)

// fakeRecorder notes what it was asked.
type fakeRecorder struct {
	allowed bool
	fail    error
	asked   string
}

func (f *fakeRecorder) Answer(ids []string, names bool) (access.Document, bool) {
	if !f.allowed {
		return access.Document{}, false
	}
	f.asked = strings.Join(ids, ",")
	if names {
		f.asked += " with names"
	}
	return access.Document{Schema: 1}, true
}

func (f *fakeRecorder) Delete(session, folder string) (int, error) {
	f.asked = "session " + session + " folder " + folder
	return 3, f.fail
}

type fakeLog struct{ errors []string }

func (*fakeLog) LogInfo(_, _, _ string)                                  {}
func (l *fakeLog) LogError(_, _, msg string)                             { l.errors = append(l.errors, msg) }
func (*fakeLog) LogProcessingTime(_, _ string, _ int64, _ int, _ string) {}
func (*fakeLog) Close() error                                            { return nil }

func TestHandlers(t *testing.T) {
	log := &fakeLog{}
	for name, c := range map[string]struct {
		method, query, site string
		denied              bool
		fail                error
		status              int
		asked, body         string
	}{
		"one session":        {method: "GET", query: "session=a", status: 200, asked: "a", body: `"schema":1`},
		"two, with names":    {method: "GET", query: "session=a&session=b&names=1", status: 200, asked: "a,b with names", body: `"schema":1`},
		"no permission":      {method: "GET", query: "session=a", denied: true, status: 403, body: NotGranted},
		"and no session":     {method: "GET", denied: true, status: 403, body: NotGranted},
		"no session":         {method: "GET", status: 400, body: "name 1 to"},
		"too many":           {method: "GET", query: strings.Repeat("session=a&", maxSessions+1), status: 400, asked: "-", body: "name 1 to"},
		"another site":       {method: "GET", query: "session=a", site: "cross-site", status: 403, body: "forbidden"},
		"delete a session":   {method: "DELETE", query: "session=a", status: 200, asked: "session a folder ", body: `{"deleted":3}`},
		"delete a folder":    {method: "DELETE", query: "folder=/w", status: 200, asked: "session  folder /w", body: `{"deleted":3}`},
		"delete both":        {method: "DELETE", query: "session=a&folder=/w", status: 400, body: "either"},
		"delete nothing":     {method: "DELETE", status: 400, body: "either"},
		"a relative folder":  {method: "DELETE", query: "folder=w", status: 400, body: "either"},
		"delete fails":       {method: "DELETE", query: "session=a", fail: errors.New("disk /private/x"), status: 500, asked: "session a folder ", body: "not deleted completely"},
		"delete from a site": {method: "DELETE", query: "session=a", site: "cross-site", status: 403, body: "forbidden"},
	} {
		rec := &fakeRecorder{allowed: !c.denied, fail: c.fail}
		h := NewGetHandler(rec)
		if c.method == http.MethodDelete {
			h = NewDeleteHandler(rec, log)
		}
		r := httptest.NewRequest(c.method, "/api/v1/access?"+c.query, nil)
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		w := httptest.NewRecorder()
		h(w, r)
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.body) || strings.Contains(w.Body.String(), "/private") {
			t.Errorf("%s: %d %q, want %d with %q", name, w.Code, w.Body, c.status, c.body)
		}
		if c.asked != "-" && rec.asked != c.asked {
			t.Errorf("%s: the record was asked %q, want %q", name, rec.asked, c.asked)
		}
	}
	if len(log.errors) != 1 || !strings.Contains(log.errors[0], "disk") {
		t.Errorf("log = %q, want the one failed delete", log.errors)
	}
}

// The texts that send the user to a permission name it as the user sees it, and
// each is off until it is granted by itself.
func TestPermissionDeclaration(t *testing.T) {
	undone := ""
	note := func(what string) func() error { return func() error { undone += what; return nil } }
	d := PermissionDeclaration(note("all "), note("names "))
	if len(d.Permissions) != 2 {
		t.Fatalf("%d permissions, want 2", len(d.Permissions))
	}
	for i, text := range []string{NotGranted, services.NamesNotAllowed} {
		p := d.Permissions[i]
		if !strings.Contains(text, `"`+p.Title+`"`) || !p.RequiresExplicitGrant {
			t.Errorf("%q does not name %+v", text, p)
		}
		if err := p.Remove(); err != nil || p.Apply != nil {
			t.Errorf("%s: remove %v, apply %v", p.Key, err, p.Apply != nil)
		}
	}
	if undone != "all names " {
		t.Errorf("taking the permissions back ran %q", undone)
	}
}

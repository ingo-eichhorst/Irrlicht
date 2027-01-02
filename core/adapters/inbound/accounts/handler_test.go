package accounts

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"irrlicht/core/domain/session"
)

func TestHandler(t *testing.T) {
	granted, built := false, 0
	h := NewHandler(func() bool { return granted }, func() session.AccountsDocument {
		built++
		return session.AccountsDocument{Schema: session.AccountsSchema, Accounts: []session.AccountLimits{{Provider: "p"}}}
	})
	get := func(site string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/accounts", nil)
		if site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
		}
		rec := httptest.NewRecorder()
		h(rec, r)
		return rec
	}
	if rec := get(""); rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != NotGranted {
		t.Errorf("without the permission: %d %q, want 403 and %q", rec.Code, rec.Body, NotGranted)
	}
	granted = true
	if rec := get("cross-site"); rec.Code != http.StatusForbidden {
		t.Errorf("another site's page: %d, want 403", rec.Code)
	}
	if built != 0 {
		t.Errorf("the document was built %d times for requests that were refused", built)
	}
	var doc session.AccountsDocument
	rec := get("")
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || rec.Code != http.StatusOK || doc.Schema != 1 || len(doc.Accounts) != 1 {
		t.Errorf("with the permission: %d %q (%v), want the document", rec.Code, rec.Body, err)
	}
	granted = false
	if rec := get(""); rec.Code != http.StatusForbidden {
		t.Errorf("after it was taken back: %d, want 403", rec.Code)
	}
}

// The refusal names the permission by the title the user sees.
func TestNotGranted_NamesThePermission(t *testing.T) {
	p := PermissionDeclaration().Permissions[0]
	if !strings.Contains(NotGranted, `"`+p.Title+`"`) || !p.RequiresExplicitGrant {
		t.Errorf("NotGranted = %q, permission = %+v", NotGranted, p)
	}
}

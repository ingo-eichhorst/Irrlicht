package session

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
)

func TestRefsFromKeepsTheLimits(t *testing.T) {
	long := strings.Repeat("ä", MaxRefValueLen+20)
	got := DefaultRefPrefixes().RefsFrom(RefSourceHerdrPaneToken, map[string]string{
		"owner_agent":                      "buil\x1bder\n",
		"owner_scope":                      long,
		"owner_empty":                      "\x00\t ",
		"owner_bad name":                   "x",
		"owner_" + strings.Repeat("n", 32): "x",
		"irr_state":                        "working",
		"other":                            "x",
		"Owner_agent":                      "x",
		"prefix_owner_is_not_at_the_start": "x",
	})
	want := Refs{
		"owner_agent": {Value: "builder", Source: RefSourceHerdrPaneToken},
		"owner_scope": {Value: strings.Repeat("ä", MaxRefValueLen), Source: RefSourceHerdrPaneToken},
	}
	if !maps.Equal(got, want) {
		t.Errorf("refs = %v, want %v", got, want)
	}
}

func TestRefsFromKeepsTheFirstSixteenNames(t *testing.T) {
	raw := map[string]string{}
	for i := range MaxRefs + 9 {
		raw[fmt.Sprintf("owner_%02d", i)] = "v"
	}
	got := DefaultRefPrefixes().RefsFrom(RefSourceHerdrPaneToken, raw)
	if len(got) != MaxRefs {
		t.Fatalf("%d refs, want %d", len(got), MaxRefs)
	}
	for i := range MaxRefs {
		if name := fmt.Sprintf("owner_%02d", i); got[name].Value != "v" {
			t.Errorf("%s is missing: %v", name, got)
		}
	}
}

func TestRefPrefixesValidate(t *testing.T) {
	for _, tc := range []struct {
		prefixes RefPrefixes
		ok       bool
	}{
		{nil, true},
		{DefaultRefPrefixes(), true},
		{RefPrefixes{"owner_", "team-"}, true},
		{RefPrefixes{"irrigation_"}, true},
		{RefPrefixes{""}, false},
		{RefPrefixes{"owner_", "a b"}, false},
		{RefPrefixes{strings.Repeat("o", 33)}, false},
		// Each of these would let irr_state in.
		{RefPrefixes{"i"}, false},
		{RefPrefixes{"irr"}, false},
		{RefPrefixes{"irr_"}, false},
		{RefPrefixes{"irr_state"}, false},
	} {
		if err := tc.prefixes.Validate(); (err == nil) != tc.ok {
			t.Errorf("Validate(%q) = %v, want ok %t", tc.prefixes, err, tc.ok)
		}
	}
}

func TestRefsWithSourceReplacesOnlyThatSource(t *testing.T) {
	r := Refs{
		"owner_agent": {"old", RefSourceHerdrPaneToken},
		"owner_run":   {"gone", RefSourceHerdrPaneToken},
		"team":        {"kept", "elsewhere"},
	}
	got := r.WithSource(RefSourceHerdrPaneToken, Refs{"owner_agent": {"new", RefSourceHerdrPaneToken}})
	want := Refs{"owner_agent": {"new", RefSourceHerdrPaneToken}, "team": {"kept", "elsewhere"}}
	if !maps.Equal(got, want) {
		t.Errorf("refs = %v, want %v", got, want)
	}
	if got := r.WithSource(RefSourceHerdrPaneToken, nil); !maps.Equal(got, Refs{"team": {"kept", "elsewhere"}}) {
		t.Errorf("with the source cleared: %v, want only the other source's", got)
	}
	if got := r.OfSource("elsewhere"); !maps.Equal(got, Refs{"team": {"kept", "elsewhere"}}) {
		t.Errorf("refs of the other source = %v, want only its own", got)
	}
}

func TestRefFilter(t *testing.T) {
	refs := Refs{"owner_agent": {Value: "builder"}, "owner_run": {Value: "a:b"}}
	for _, tc := range []struct {
		params    []string
		ok, match bool
	}{
		{nil, true, true},
		{[]string{"owner_agent:builder"}, true, true},
		{[]string{"owner_run:a:b"}, true, true},
		{[]string{"owner_agent:builder", "owner_run:a:b"}, true, true},
		{[]string{"owner_agent:builder", "owner_run:other"}, true, false},
		{[]string{"owner_scope:x"}, true, false},
		{[]string{"owner_agent:builder", "owner_agent:builder"}, true, true},
		{[]string{"owner_agent:builder", "owner_agent:planner"}, false, false},
		{[]string{""}, false, false},
		{[]string{"owner_agent"}, false, false},
		{[]string{"owner_agent:"}, false, false},
		{[]string{":builder"}, false, false},
		{[]string{"owner agent:builder"}, false, false},
	} {
		f, err := ParseRefFilter(tc.params)
		if (err == nil) != tc.ok {
			t.Errorf("ParseRefFilter(%q) error = %v, want ok %t", tc.params, err, tc.ok)
			continue
		}
		if err == nil && f.Match(refs.Values()) != tc.match {
			t.Errorf("%q matches = %t, want %t", tc.params, !tc.match, tc.match)
		}
		if err == nil && len(tc.params) > 0 && f.Match(nil) {
			t.Errorf("%q matches a session without refs", tc.params)
		}
	}
}

func TestSessionWithoutRefsHasNoRefsField(t *testing.T) {
	out, err := json.Marshal(&SessionState{SessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "refs") {
		t.Errorf("a session without refs serializes as %s", out)
	}
}

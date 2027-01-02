package filesystem

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"irrlicht/core/domain/session"
)

func TestLoadRefPrefixes(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		want       session.RefPrefixes
		ok         bool
	}{
		{"own list", `{"prefixes":["team_","owner_"]}`, session.RefPrefixes{"team_", "owner_"}, true},
		{"empty list switches it off", `{"prefixes":[]}`, nil, true},
		{"irrlicht's own names", `{"prefixes":["owner_","irr_"]}`, nil, false},
		{"misspelled key", `{"prefix":["owner_"]}`, nil, false},
		{"no list", `{}`, nil, false},
		{"not JSON", `owner_`, nil, false},
		{"more text", `{"prefixes":["owner_"]} {"prefixes":[]}`, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, RefSettingsFile), []byte(tc.file), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := LoadRefPrefixes(dir)
			if (err == nil) != tc.ok || !slices.Equal(got, tc.want) {
				t.Errorf("LoadRefPrefixes = %q, %v; want %q, ok %t", got, err, tc.want, tc.ok)
			}
		})
	}

	got, err := LoadRefPrefixes(t.TempDir())
	if err != nil || !slices.Equal(got, session.DefaultRefPrefixes()) {
		t.Errorf("without a file: %q, %v; want the default list", got, err)
	}
}

package filesystem

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"irrlicht/core/domain/session"
)

func TestAccountUsageStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	store := NewAccountUsageStore(dir)
	if got, err := store.Load(); got != nil || err != nil {
		t.Errorf("without a file: %v, %v; want nothing and no error", got, err)
	}
	w := session.UsedWindow{
		PlanWindow: session.PlanWindow{Minutes: 300, ResetsAt: 9, UsedPercent: 12.5, SampledAt: 7},
		Measure:    "ai_credits", ConfirmedAt: 8, SharedSince: 6,
	}
	w.Give("s1a", "s1", 3)
	want := []session.SubscriptionUsage{{
		QuotaSubject: session.QuotaSubject{Provider: "p", AccountRef: "a", Scope: session.QuotaScopeLimit, ID: "x"},
		PlanType:     "pro", Source: "hook", Windows: []session.UsedWindow{w},
	}}
	if err := store.Save(want); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Load(); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("loaded %+v (%v), want %+v", got, err, want)
	}
	for path, mode := range map[string]os.FileMode{dir: 0o700, store.path: 0o600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v (%v), want %v", path, info, err, mode)
		}
	}
	for _, text := range []string{"{", `{"version":2,"accounts":[]}`} {
		if err := os.WriteFile(store.path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := store.Load(); err == nil {
			t.Errorf("read %v from %s, want an error", got, text)
		}
	}
}

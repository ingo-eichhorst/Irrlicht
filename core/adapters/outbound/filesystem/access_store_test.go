package filesystem

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"irrlicht/core/domain/access"
)

func accessRecord(id string) *access.Record {
	at := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	rec := access.NewRecord(access.Session{ID: id, ParentID: "p", Adapter: "a", Folder: "/w"}, at)
	rec.Add(&access.Pass{Calls: []access.Call{{ID: "1", Tool: "Read", At: at,
		Targets: []access.Target{{Area: access.File, Name: "/w/a", Use: access.Read, Source: access.FromToolCall}}}}}, at)
	return rec
}

func TestAccessStore(t *testing.T) {
	dir := t.TempDir()
	s := NewAccessStore(dir)
	if rec, err := s.Load("none"); rec != nil || err != nil {
		t.Errorf("a session without a record = %v, %v", rec, err)
	}
	if all, err := s.All(); len(all) != 0 || err != nil {
		t.Errorf("an empty store = %v, %v", all, err)
	}
	if err := s.Expire(time.Now()); err != nil {
		t.Errorf("expiring an empty store: %v", err)
	}

	ids := []string{"one", "../../escape", "a/b:c"}
	for _, id := range ids {
		if err := s.Save(accessRecord(id)); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Load(id); err != nil || !reflect.DeepEqual(got, accessRecord(id)) {
			t.Errorf("%q: read back %+v (%v)", id, got, err)
		}
	}
	if all, err := s.All(); len(all) != len(ids) || err != nil {
		t.Errorf("all = %d records (%v), want %d", len(all), err, len(ids))
	}

	// Only this user may open the folder and its files, and no id leads out of it.
	folder := filepath.Join(dir, "access")
	files, err := os.ReadDir(folder)
	if err != nil || len(files) != len(ids) {
		t.Fatalf("%d files in the folder (%v), want %d", len(files), err, len(ids))
	}
	for _, path := range []string{folder, filepath.Join(folder, files[0].Name())} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v: others can read it", path, info.Mode())
		}
	}

	old := time.Now().Add(-48 * time.Hour)
	half := filepath.Join(folder, "left-by-a-crash.tmp")
	if err := os.WriteFile(half, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{s.file("one"), half} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Expire(time.Now().Add(-24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if files, _ := os.ReadDir(folder); len(files) != len(ids)-1 {
		t.Errorf("%d files after expiry, want %d", len(files), len(ids)-1)
	}
	if rec, _ := s.Load("one"); rec != nil {
		t.Error("the old record is still there")
	}

	if err := s.DeleteAll(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Errorf("the folder is still there: %v", err)
	}
}

// A record that cannot be read is an error, never "nothing recorded".
func TestAccessStore_UnreadableRecord(t *testing.T) {
	s := NewAccessStore(t.TempDir())
	for name, content := range map[string]string{
		"not JSON": "{", "another version": `{"version":2,"session_id":"x"}`, "no session": `{"version":1}`, "empty": "",
	} {
		if err := s.Save(accessRecord("good")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(s.file("x"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if rec, err := s.Load("x"); rec != nil || err == nil {
			t.Errorf("%s: %v, %v; want an error", name, rec, err)
		}
		if all, err := s.All(); len(all) != 1 || err == nil {
			t.Errorf("%s: all = %d records, %v; want the good one and an error", name, len(all), err)
		}
	}
}

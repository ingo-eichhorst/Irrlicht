package filesystem

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

// quotaDay is the start of the log in these tests: a full hour, so that the
// offsets below name the hour they fall in.
var quotaDay = time.Unix(1_800_000_000, 0)

const (
	quotaWeek      = 7 * 24 * 60
	quotaWeekReset = 1_800_500_000 // in the middle of a minute
)

func openQuotaLog(t *testing.T, dir string) *QuotaLog {
	t.Helper()
	l, err := OpenQuotaLog(dir, 400, quotaDay)
	if err != nil {
		t.Fatalf("OpenQuotaLog: %v", err)
	}
	return l
}

// quotaReading is a reading of account a, at the given number of seconds after
// the log began, with its 7-day window at used percent.
func quotaReading(after int64, used float64, change ...func(*session.RateLimitSnapshot)) *session.RateLimitSnapshot {
	s := &session.RateLimitSnapshot{
		SampledAt: quotaDay.Unix() + after, Provider: session.ProviderAnthropic, ConfirmedAccountRef: "a",
		AttributionQuality: session.AttributionQualityConfirmed,
		Windows:            []session.RateLimitWindow{{UsedPercent: used, WindowMinutes: quotaWeek, ResetsAt: quotaWeekReset}},
	}
	for _, c := range change {
		c(s)
	}
	return s
}

func recordQuota(t *testing.T, l *QuotaLog, readings ...*session.RateLimitSnapshot) {
	t.Helper()
	for _, r := range readings {
		if err := l.Record(r); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
}

// quotaFiles is every row in dir, by file name.
func quotaFiles(t *testing.T, dir string) map[string][]session.QuotaReading {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*"+quotaFileExt))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]session.QuotaReading{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for sc := bufio.NewScanner(bytes.NewReader(data)); sc.Scan(); {
			var r session.QuotaReading
			if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
				t.Fatalf("%s: %v", p, err)
			}
			files[filepath.Base(p)] = append(files[filepath.Base(p)], r)
		}
	}
	return files
}

// quotaPercents is the first window's percentage in each row of file.
func quotaPercents(t *testing.T, dir, file string) []float64 {
	t.Helper()
	var got []float64
	for _, r := range quotaFiles(t, dir)[file] {
		got = append(got, r.Windows[0].UsedPercent)
	}
	return got
}

func TestQuotaLog_ARowPerValueAndHour(t *testing.T) {
	resetMoves := func(by int64) func(*session.RateLimitSnapshot) {
		return func(s *session.RateLimitSnapshot) { s.Windows[0].ResetsAt += by }
	}
	type readings = []*session.RateLimitSnapshot
	for name, tc := range map[string]struct {
		readings readings
		want     []float64
	}{
		"a changed value is a row":             {readings{quotaReading(0, 40), quotaReading(1, 41)}, []float64{40, 41}},
		"the same value is none":               {readings{quotaReading(0, 40), quotaReading(3599, 40)}, []float64{40}},
		"but it is one in the next hour":       {readings{quotaReading(0, 40), quotaReading(3600, 40)}, []float64{40, 40}},
		"two sessions in turn are two rows":    {readings{quotaReading(0, 40), quotaReading(1, 38), quotaReading(2, 40), quotaReading(3, 38)}, []float64{40, 38}},
		"an older reading of a stored value":   {readings{quotaReading(7200, 40), quotaReading(0, 40)}, []float64{40}},
		"noise in the percentage is no change": {readings{quotaReading(0, 14), quotaReading(1, 14.000000000000002)}, []float64{14}},
		"seconds in the reset are no change":   {readings{quotaReading(0, 40), quotaReading(1, 40, resetMoves(5)), quotaReading(2, 40, resetMoves(-5))}, []float64{40}},
		"another reset time is one":            {readings{quotaReading(0, 40), quotaReading(1, 40, resetMoves(3600))}, []float64{40, 40}},
		"another plan is one":                  {readings{quotaReading(0, 40), quotaReading(1, 40, func(s *session.RateLimitSnapshot) { s.PlanType = "max" })}, []float64{40, 40}},
		// What the account binder does to a stored reading after another login.
		"a reading that lost its product is none": {readings{quotaReading(0, 40, func(s *session.RateLimitSnapshot) { s.Product = "p" }), quotaReading(0, 40)}, []float64{40}},
		"99.96 is not 100":                        {readings{quotaReading(0, 99.96), quotaReading(1, 100)}, []float64{99.96, 100}},
		"from before the log began":               {readings{quotaReading(-1, 40), quotaReading(0, 41)}, []float64{41}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			recordQuota(t, openQuotaLog(t, dir), tc.readings...)
			got := quotaPercents(t, dir, "anthropic_a.jsonl")
			if !slices.Equal(got, tc.want) {
				t.Fatalf("rows = %v, want %v", got, tc.want)
			}
		})
	}
}

// A row holds all that was reported, so that a reader can decide later what a
// window is.
func TestQuotaLog_KeepsEveryAllowanceWindow(t *testing.T) {
	dir := t.TempDir()
	recordQuota(t, openQuotaLog(t, dir), quotaReading(10, 40, func(s *session.RateLimitSnapshot) {
		s.Product, s.PlanType = "Product", "type"
		s.Windows = append(s.Windows,
			session.RateLimitWindow{UsedPercent: 7.25, WindowMinutes: 300, ResetsAt: 5, Measure: "credits", LimitKind: session.LimitKindAllowance},
			session.RateLimitWindow{UsedPercent: 90, WindowMinutes: 1, LimitKind: session.LimitKindThroughput})
	}))
	rows := quotaFiles(t, dir)["anthropic_a.jsonl"]
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one", rows)
	}
	got, _ := json.Marshal(rows[0])
	want := `{"ts":1800000010,"provider":"anthropic","account_ref":"a","product":"Product","plan_type":"type","windows":[` +
		`{"used_percent":40,"window_minutes":10080,"resets_at":1800500000},` +
		`{"used_percent":7.25,"window_minutes":300,"resets_at":5,"measure":"credits","limit_kind":"allowance"}]}`
	if string(got) != want {
		t.Errorf("row =\n%s\nwant\n%s", got, want)
	}
}

func TestQuotaLog_LeavesOutWhatSaysNothingNew(t *testing.T) {
	dir := t.TempDir()
	recordQuota(t, openQuotaLog(t, dir), nil,
		quotaReading(0, 40, func(s *session.RateLimitSnapshot) { s.Windows = nil; s.Credits = &session.CreditsSnapshot{Balance: 5} }),
		quotaReading(0, 40, func(s *session.RateLimitSnapshot) { s.Windows[0].LimitKind = session.LimitKindThroughput }),
		quotaReading(0, 40, func(s *session.RateLimitSnapshot) { s.Provider = "" }),
		quotaReading(0, 40, func(s *session.RateLimitSnapshot) { s.AttributionQuality = "" }),
		quotaReading(0, 40, func(s *session.RateLimitSnapshot) { s.RetrievalFailure = "network" }),
	)
	if files := quotaFiles(t, dir); len(files) != 0 {
		t.Errorf("stored %+v, want nothing", files)
	}
}

func TestQuotaLog_NeverMixesSubscriptions(t *testing.T) {
	account := func(ref string) func(*session.RateLimitSnapshot) {
		return func(s *session.RateLimitSnapshot) { s.ConfirmedAccountRef = ref }
	}
	group := func(name string) func(*session.RateLimitSnapshot) {
		return func(s *session.RateLimitSnapshot) { s.QuotaScope, s.QuotaID = session.QuotaScopeModelGroup, name }
	}
	dir := t.TempDir()
	// The same value each time: only the subscription makes it news.
	recordQuota(t, openQuotaLog(t, dir),
		quotaReading(0, 40, account("a")), quotaReading(0, 40, account("b")), quotaReading(0, 40, account("")),
		// Two accounts whose refs give the same file name.
		quotaReading(0, 40, account("x/y")), quotaReading(0, 40, account("x?y")),
		quotaReading(0, 40, account(""), group("gemini")), quotaReading(0, 40, account(""), group("other")),
		// A model with a limit of its own.
		quotaReading(0, 40, func(s *session.RateLimitSnapshot) { s.QuotaScope, s.QuotaID = session.QuotaScopeLimit, "own" }),
		// Any other scope names a key with a name that changes at each start.
		quotaReading(1, 40, account(""), func(s *session.RateLimitSnapshot) { s.QuotaScope, s.QuotaID = session.BalanceScopeAPIKey, "k" }),
	)
	got := map[string][]string{}
	for file, rows := range quotaFiles(t, dir) {
		for _, r := range rows {
			got[file] = append(got[file], r.AccountRef+"|"+r.QuotaScope+"|"+r.QuotaID)
		}
	}
	want := map[string][]string{
		"anthropic_a.jsonl": {"a||"}, "anthropic_b.jsonl": {"b||"}, "anthropic_unconfirmed.jsonl": {"||"},
		"anthropic_x_y.jsonl": {"x/y||", "x?y||"}, "anthropic_a_own.jsonl": {"a|limit|own"},
		"anthropic_unconfirmed_gemini.jsonl": {"|model_group|gemini"}, "anthropic_unconfirmed_other.jsonl": {"|model_group|other"},
	}
	if g, w := toJSON(t, got), toJSON(t, want); g != w {
		t.Errorf("stored %s\nwant   %s", g, w)
	}
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestQuotaLog_SurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	recordQuota(t, openQuotaLog(t, dir), quotaReading(0, 40), quotaReading(5, 41))

	l, err := OpenQuotaLog(dir, 400, quotaDay.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got := l.Since(); !got.Equal(quotaDay) {
		t.Errorf("Since = %v after a restart, want %v", got, quotaDay)
	}
	// An idle session still has the older value.
	recordQuota(t, l, quotaReading(0, 40), quotaReading(6, 41), quotaReading(7, 42))
	if got := toJSON(t, quotaPercents(t, dir, "anthropic_a.jsonl")); got != "[40,41,42]" {
		t.Errorf("rows = %s, want [40,41,42]", got)
	}
}

func TestQuotaLog_KeepsRowsFor400Days(t *testing.T) {
	dir := t.TempDir()
	recordQuota(t, openQuotaLog(t, dir), quotaReading(0, 40), quotaReading(24*3600, 41))
	if _, err := OpenQuotaLog(dir, 400, quotaDay.AddDate(0, 0, 400).Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := toJSON(t, quotaPercents(t, dir, "anthropic_a.jsonl")); got != "[41]" {
		t.Errorf("rows = %s, want [41]", got)
	}
}

// Readings gives back what every file holds, in the order of time.
func TestQuotaLog_Readings(t *testing.T) {
	dir := t.TempDir()
	l := openQuotaLog(t, dir)
	recordQuota(t, l, quotaReading(7, 43), quotaReading(5, 41, func(s *session.RateLimitSnapshot) { s.ConfirmedAccountRef = "b" }))
	fillInQuota(t, l, 1, quotaReading(-10, 3))
	// A line that is being written does not hide the ones before it.
	f, err := os.OpenFile(filepath.Join(dir, "anthropic_a.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"ts":18000`); err != nil {
		t.Fatal(err)
	}
	f.Close()

	got, err := l.Readings()
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, r := range got {
		rows = append(rows, fmt.Sprintf("%d %q %v%% %v", r.TS-quotaDay.Unix(), r.AccountRef, r.Windows[0].UsedPercent, r.FilledIn))
	}
	want := []string{`-10 "" 3% true`, `5 "b" 41% false`, `7 "a" 43% false`}
	if !slices.Equal(rows, want) {
		t.Errorf("Readings = %q, want %q", rows, want)
	}

	// A file that cannot be read must not look like a subscription without use.
	if err := os.WriteFile(filepath.Join(dir, "other.jsonl"), nil, 0); err != nil {
		t.Fatal(err)
	}
	if got, err := l.Readings(); !errors.Is(err, os.ErrPermission) {
		t.Errorf("with an unreadable file: %d readings and the error %v, want the permission error", len(got), err)
	}
}

// A torn last line costs that line, and not the reading that comes after it.
func TestQuotaLog_TornLastLine(t *testing.T) {
	dir := t.TempDir()
	recordQuota(t, openQuotaLog(t, dir), quotaReading(0, 40))
	f, err := os.OpenFile(filepath.Join(dir, "anthropic_a.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"ts":18000`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	recordQuota(t, openQuotaLog(t, dir), quotaReading(9, 42))
	if got := toJSON(t, quotaPercents(t, dir, "anthropic_a.jsonl")); got != "[40,42]" {
		t.Errorf("rows = %s, want [40,42]", got)
	}
}

func TestQuotaLog_FilesAreForTheUserOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "quota")
	l := openQuotaLog(t, dir)
	recordQuota(t, l, quotaReading(0, 40))
	fillInQuota(t, l, 1, quotaReading(-10, 3))
	for path, want := range map[string]os.FileMode{
		dir: 0o700, filepath.Join(dir, "anthropic_a.jsonl"): 0o600,
		filepath.Join(dir, quotaStateFile): 0o600, filepath.Join(dir, codexPastFile): 0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s has mode %o, want %o", path, got, want)
		}
	}
}

// fillInQuota fills in readings and requires the number of rows that makes.
func fillInQuota(t *testing.T, l *QuotaLog, want int, readings ...*session.RateLimitSnapshot) {
	t.Helper()
	n, err := l.FillInCodexPast(func(found func(*session.RateLimitSnapshot)) error {
		for _, r := range readings {
			found(r)
		}
		return nil
	})
	if err != nil || n != want {
		t.Fatalf("FillInCodexPast = %d, %v, want %d rows", n, err, want)
	}
}

func TestQuotaLog_FillInCodexPast(t *testing.T) {
	dir := t.TempDir()
	l := openQuotaLog(t, dir)
	recordQuota(t, l, quotaReading(0, 50))
	separate := quotaReading(-7199, 10, func(s *session.RateLimitSnapshot) { s.QuotaScope, s.QuotaID = session.QuotaScopeLimit, "own" })
	fillInQuota(t, l, 4,
		separate,                                         // the same hour and value, but another limit
		quotaReading(-3600, 20), quotaReading(-7200, 10), // files come in any order
		quotaReading(-7100, 10), quotaReading(-7150, 10), // the same hour and value
		quotaReading(-10, 10), // the same value in another hour
		quotaReading(0, 60),   // the log had begun
		quotaReading(1, 61),
	)
	rows := quotaFiles(t, dir)[codexPastFile]
	var got [][2]float64
	for _, r := range rows {
		got = append(got, [2]float64{float64(r.TS - quotaDay.Unix()), r.Windows[0].UsedPercent})
		if !r.FilledIn || r.AccountRef != "" {
			t.Errorf("row %+v is not marked as filled in without an account", r)
		}
	}
	if g := toJSON(t, got); g != "[[-7200,10],[-7199,10],[-3600,20],[-10,10]]" {
		t.Errorf("rows = %s, want [[-7200,10],[-7199,10],[-3600,20],[-10,10]]", g)
	}

	before := toJSON(t, quotaFiles(t, dir))
	fillInQuota(t, l, 0, quotaReading(-5000, 77))
	fillInQuota(t, openQuotaLog(t, dir), 0, quotaReading(-5000, 77)) // after a restart
	if after := toJSON(t, quotaFiles(t, dir)); after != before {
		t.Errorf("a second run changed the log\nfrom %s\nto   %s", before, after)
	}
}

// A read that stops in the middle stores nothing, and the next one starts anew.
func TestQuotaLog_FailedFillInStoresNothing(t *testing.T) {
	dir := t.TempDir()
	l := openQuotaLog(t, dir)
	stopped := errors.New("stopped")
	n, err := l.FillInCodexPast(func(found func(*session.RateLimitSnapshot)) error {
		found(quotaReading(-10, 10))
		return stopped
	})
	if n != 0 || !errors.Is(err, stopped) || l.CodexPastDone() || len(quotaFiles(t, dir)) != 0 {
		t.Fatalf("a failed read gave %d rows, error %v, done %v, files %v", n, err, l.CodexPastDone(), quotaFiles(t, dir))
	}
	fillInQuota(t, l, 1, quotaReading(-10, 10))
}

// Without its state the log cannot know what was filled in. It goes on with the
// live readings and fills in nothing a second time.
func TestQuotaLog_LostState(t *testing.T) {
	for name, lose := range map[string]func(path string) error{
		"removed":      os.Remove,
		"empty":        func(path string) error { return os.WriteFile(path, nil, 0o600) },
		"cut off":      func(path string) error { return os.WriteFile(path, []byte("{"), 0o600) },
		"no beginning": func(path string) error { return os.WriteFile(path, []byte(`{"since":0}`), 0o600) },
		"another kind": func(path string) error { return os.WriteFile(path, []byte("[]"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			recordQuota(t, openQuotaLog(t, dir), quotaReading(0, 40))
			if err := lose(filepath.Join(dir, quotaStateFile)); err != nil {
				t.Fatal(err)
			}
			l := openQuotaLog(t, dir)
			if !l.CodexPastDone() || !l.Since().Equal(quotaDay) {
				t.Errorf("done = %v, since = %v, want done and now", l.CodexPastDone(), l.Since())
			}
			recordQuota(t, l, quotaReading(1, 41))
			if got := toJSON(t, quotaPercents(t, dir, "anthropic_a.jsonl")); got != "[40,41]" {
				t.Errorf("rows = %s, want [40,41]", got)
			}
		})
	}
}

// What is not stored now cannot be fetched later, so trouble with one file must
// not stop the others.
func TestQuotaLog_StoresOnWithAnUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	recordQuota(t, openQuotaLog(t, dir), quotaReading(0, 40))
	unreadable := filepath.Join(dir, "other.jsonl")
	if err := os.WriteFile(unreadable, nil, 0); err != nil {
		t.Fatal(err)
	}
	l, err := OpenQuotaLog(dir, 400, quotaDay)
	if l == nil || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("OpenQuotaLog = %v, %v, want a log and the permission error", l, err)
	}
	recordQuota(t, l, quotaReading(1, 40), quotaReading(2, 41))
	if err := os.Remove(unreadable); err != nil {
		t.Fatal(err)
	}
	if got := toJSON(t, quotaPercents(t, dir, "anthropic_a.jsonl")); got != "[40,41]" {
		t.Errorf("rows = %s, want [40,41]", got)
	}
}

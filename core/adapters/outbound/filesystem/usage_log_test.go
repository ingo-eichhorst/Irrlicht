package filesystem

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"irrlicht/core/ports/outbound"
)

func appendText(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// readOn adds all rows that the reader has for now to logs.
func readOn(t *testing.T, r outbound.UsageLogReader, max int, logs map[string][]outbound.UsageRow) {
	t.Helper()
	for {
		part, err := r.Next(max)
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		if len(part.Rows) == 0 {
			return
		}
		if len(part.Rows) > max {
			t.Fatalf("a part of %d rows, want at most %d", len(part.Rows), max)
		}
		logs[part.Log] = append(logs[part.Log], part.Rows...)
	}
}

func seconds(rows []outbound.UsageRow) string {
	var ts []string
	for _, r := range rows {
		ts = append(ts, fmt.Sprint(r.TS))
	}
	return strings.Join(ts, " ")
}

func TestUsageLogReaderReturnsEachRowOnce(t *testing.T) {
	dir := t.TempDir()
	tracker := NewCostTrackerWithDir(dir)
	r := tracker.OpenUsageLog()
	logs := map[string][]outbound.UsageRow{}
	readOn(t, r, 2, logs)

	a := filepath.Join(dir, "a.jsonl")
	appendText(t, a, "{\"ts\":1,\"session\":\"s\",\"cost\":0.5}\n{\"ts\":2}\n\nno row\n{\"ts\":3}\n{\"ts\":4")
	appendText(t, filepath.Join(dir, "b.jsonl"), "{\"ts\":11}\n")
	appendText(t, filepath.Join(dir, "note.txt"), "{\"ts\":99}\n")
	readOn(t, r, 2, logs)
	if got := seconds(logs["a"]); got != "1 2 3" {
		t.Errorf("log a: %q, want 1 2 3: the line without its end is still being written", got)
	}
	appendText(t, a, "4}\n{\"ts\":5}\n")
	appendText(t, filepath.Join(dir, "c.jsonl"), "{\"ts\":21}\n")
	readOn(t, r, 2, logs)
	readOn(t, r, 2, logs)
	if got := seconds(logs["a"]) + "|" + seconds(logs["b"]) + "|" + seconds(logs["c"]); got != "1 2 3 44 5|11|21" {
		t.Errorf("after more rows: %q, want 1 2 3 44 5|11|21", got)
	}
	if len(logs) != 3 {
		t.Errorf("logs %v, want a, b and c", logs)
	}
	if logs["a"][0] != (outbound.UsageRow{TS: 1, Session: "s", Cost: 0.5}) {
		t.Errorf("the first row is %+v", logs["a"][0])
	}
}

func TestUsageLogReaderWithoutDirectory(t *testing.T) {
	r := NewCostTrackerWithDir(filepath.Join(t.TempDir(), "none")).OpenUsageLog()
	if part, err := r.Next(10); err != nil || len(part.Rows) != 0 {
		t.Errorf("got %+v, %v: want nothing, and no error", part, err)
	}
}

// TestUsageLogReaderNoticesARewrittenLog: what was read before is not the log
// any more, so reading on would leave rows out or count them twice.
func TestUsageLogReaderNoticesARewrittenLog(t *testing.T) {
	content := "{\"ts\":1}\n{\"ts\":2}\n"
	for name, change := range map[string]func(t *testing.T, path string){
		"replaced by a longer one": func(t *testing.T, path string) {
			appendText(t, path+".new", content+content)
			if err := os.Rename(path+".new", path); err != nil {
				t.Fatal(err)
			}
		},
		"cut short": func(t *testing.T, path string) {
			if err := os.Truncate(path, 9); err != nil {
				t.Fatal(err)
			}
		},
		"removed": func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		},
	} {
		for when, max := range map[string]int{"between two reads": 10, "in the middle of a log": 1} {
			t.Run(name+" "+when, func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, "a.jsonl")
				appendText(t, path, content)
				r := NewCostTrackerWithDir(dir).OpenUsageLog()
				if _, err := r.Next(max); err != nil {
					t.Fatalf("the first read: %v", err)
				}
				change(t, path)
				if max == 1 && name == "cut short" {
					// 9 bytes is what was read: nothing was lost yet.
					if err := os.Truncate(path, 5); err != nil {
						t.Fatal(err)
					}
				}
				if part, err := r.Next(max); !errors.Is(err, errUsageLogRewritten) {
					t.Errorf("got %+v, %v, want errUsageLogRewritten", part, err)
				}
			})
		}
	}
}

// TestUsageRowHasEveryColumn: each column of the cost log is either shared, or
// named here as one that is not. A new one fails until somebody decides.
func TestUsageRowHasEveryColumn(t *testing.T) {
	notShared := map[string]string{
		"AttributionQuality": "says how the provider was found out; no chart reads it",
		"Account":            "names the subscription account that paid; the history does not say it",
		"Share":              "a part of that account's plan, which means nothing without the account and its price",
		"Uncovered":          "the part of Cost that no share covers; Cost itself is shared",
		"Refs":               "an orchestrator's labels, read for this machine only; a request by machine refuses ?ref=",
	}
	shared := reflect.TypeOf(outbound.UsageRow{})
	row := reflect.TypeOf(snapshotRow{})
	for i := 0; i < row.NumField(); i++ {
		name := row.Field(i).Name
		_, isShared := shared.FieldByName(name)
		if isShared == (notShared[name] != "") {
			t.Errorf("snapshotRow.%s: shared=%v, listed as not shared=%v: want exactly one", name, isShared, notShared[name] != "")
		}
	}
	// Every shared column survives the way there and back.
	full := reflect.New(row).Elem()
	for i := 0; i < row.NumField(); i++ {
		if notShared[row.Field(i).Name] != "" {
			continue
		}
		switch f := full.Field(i); f.Kind() {
		case reflect.String:
			f.SetString(fmt.Sprint("text", i))
		case reflect.Int64:
			f.SetInt(int64(i + 1))
		case reflect.Float64:
			f.SetFloat(float64(i) + 0.5)
		default:
			t.Fatalf("snapshotRow.%s is a %s: teach this test to fill it", row.Field(i).Name, f.Kind())
		}
	}
	want := full.Interface().(snapshotRow)
	if got := snapshotRowOf(want.usageRow()); !reflect.DeepEqual(got, want) {
		t.Errorf("there and back: %+v, want %+v", got, want)
	}
}

// TestCostSeriesWithoutARangeReadsNothing: a range without a length is an empty
// chart, also while the cost logs cannot be read.
func TestCostSeriesWithoutARangeReadsNothing(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "cost")
	appendText(t, notADir, "a file where the directory should be")
	tracker := NewCostTrackerWithDir(notADir)
	got, err := tracker.CostSeries(outbound.SeriesQuery{Start: 1000, End: 1000, BucketSeconds: 60, Group: "project"})
	if err != nil || got == nil || len(got.BucketStarts) != 0 || got.BucketStarts == nil {
		t.Errorf("no range: %+v, %v, want an empty series", got, err)
	}
	if _, err := tracker.CostSeries(outbound.SeriesQuery{Start: 1000, End: 2000, BucketSeconds: 60, Group: "project"}); err == nil {
		t.Error("a range over logs that cannot be read gives no error")
	}
}

// TestCostSeriesOfEqualsTheFiles compares both ways into the calculation over
// random logs, one of whose names sorts differently with and without ".jsonl".
// Half of the rows have a share of a priced plan, which only the files know: a
// question on the plan basis gets the API token price from memory.
func TestCostSeriesOfEqualsTheFiles(t *testing.T) {
	for seed := int64(0); seed < 25; seed++ {
		rng := rand.New(rand.NewSource(seed))
		dir := t.TempDir()
		tracker := NewCostTrackerWithDir(dir)
		tracker.SetPlanPrices(fixedPlanPrice(100, 1<<40, 100))
		share := 0.0
		for i := 0; i < 200; i++ {
			log := []string{"p", "p-q", "p.r", "z"}[rng.Intn(4)]
			account := []string{"", planTestAccount}[rng.Intn(2)]
			if account != "" {
				share += rng.Float64() / 10
			}
			row, err := json.Marshal(snapshotRow{
				Account: account, Share: share, Uncovered: rng.Float64() / 2,
				TS: int64(i * 50), Session: fmt.Sprint("s", rng.Intn(5)),
				Project: []string{"", "same", log}[rng.Intn(3)], Branch: []string{"", "main"}[rng.Intn(2)],
				Provider: []string{"", "anthropic"}[rng.Intn(2)], Model: []string{"", "m"}[rng.Intn(2)],
				Cost: rng.Float64(), CO2Grams: rng.Float64(),
				CumIn: rng.Int63n(9000), CumOut: rng.Int63n(900), CumRead: rng.Int63n(90000), CumCreate: rng.Int63n(900),
			})
			if err != nil {
				t.Fatal(err)
			}
			appendText(t, filepath.Join(dir, log+costFileExt), string(row)+"\n")
		}
		logs := map[string][]outbound.UsageRow{}
		readOn(t, tracker.OpenUsageLog(), 1+rng.Intn(50), logs)
		for _, group := range []string{"project", "branch", "provider", "model", "session"} {
			for _, metric := range []string{"cost", "tokens", "co2"} {
				q := outbound.SeriesQuery{Start: 2000, End: 9000, BucketSeconds: 700, Group: group, Metric: metric}
				want, err := tracker.CostSeries(q)
				if err != nil {
					t.Fatal(err)
				}
				got, err := CostSeriesOf(q, logs, 1_000_000)
				if err != nil {
					t.Fatal(err)
				}
				if len(want.Totals) == 0 || want.TokenSplit != nil && want.TokenSplit.Cache == 0 {
					t.Fatalf("seed %d, %s by %s: nothing to compare: %+v", seed, metric, group, want)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("seed %d, %s by %s: from memory %+v, from the files %+v", seed, metric, group, got, want)
				}
				q.PlanBasis = true
				if got, err := CostSeriesOf(q, logs, 1_000_000); err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("seed %d, %s by %s on the plan basis: from memory %+v (%v), want the API token price %+v", seed, metric, group, got, err, want)
				}
				if plan, err := tracker.CostSeries(q); err != nil || (metric == "cost") == reflect.DeepEqual(plan.Totals, want.Totals) {
					t.Fatalf("seed %d, %s by %s: the files on the plan basis give %+v (%v), the API token price gives %+v", seed, metric, group, plan, err, want)
				}
			}
		}
	}
}

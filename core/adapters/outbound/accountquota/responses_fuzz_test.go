package accountquota_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/copilotaccountapi"
	"irrlicht/core/adapters/outbound/deepseekaccountapi"
	"irrlicht/core/adapters/outbound/minimaxaccountapi"
	"irrlicht/core/adapters/outbound/mistralvibe"
	"irrlicht/core/adapters/outbound/museaccountapi"
	"irrlicht/core/adapters/outbound/openrouteraccountapi"
	"irrlicht/core/adapters/outbound/zaiaccountapi"
)

// quotaParsers reads a provider's answer about the user's quota. Each value is
// what the daemon goes on to use.
var quotaParsers = map[string]func([]byte) (any, error){
	"copilot": func(b []byte) (any, error) { return copilotaccountapi.BuildSnapshot(b, fuzzNow) },
	"deepseek": func(b []byte) (any, error) {
		return deepseekaccountapi.BuildSnapshot(b, fuzzNow)
	},
	"meta":               func(b []byte) (any, error) { return museaccountapi.BuildSnapshot(b, fuzzNow) },
	"minimax":            func(b []byte) (any, error) { return minimaxaccountapi.Parse(b, fuzzNow) },
	"mistral":            func(b []byte) (any, error) { return mistralvibe.ParseUsage(b) },
	"openrouter credits": func(b []byte) (any, error) { return openrouteraccountapi.ParseCredits(b) },
	"openrouter key":     func(b []byte) (any, error) { return openrouteraccountapi.ParseKey(b) },
	"zai":                func(b []byte) (any, error) { return zaiaccountapi.Parse(b) },
}

// fuzzNow lies in the usage window of the MiniMax fixture, which its parser
// refuses once the window is over.
var fuzzNow = time.UnixMilli(1796729661813).UTC()

// FuzzQuotaResponse feeds one body to a provider's parser. It must not panic,
// and a value it accepts must survive the JSON the daemon sends to the
// dashboard, which has no infinity and no NaN. Seeds are the answers in
// replaydata/providers/ and three written here, each tried on every parser.
// .github/workflows/fuzz.yml mutates them every night.
func FuzzQuotaResponse(f *testing.F) {
	names := make([]string, 0, len(quotaParsers))
	for name := range quotaParsers {
		names = append(names, name)
	}
	slices.Sort(names)
	fixtures, err := filepath.Glob(filepath.Join("..", "..", "..", "..", "replaydata", "providers", "*", "fixtures", "*.json"))
	if err != nil {
		f.Fatal(err)
	}
	bodies := [][]byte{
		// Two fixtures hold less than the answer their parser reads: Meta's has
		// no usage, and Mistral's is without its envelope.
		[]byte(`{"is_subs_active":true,"subs_usage":{"window":{"used_percent":1,"resets_at":1796731215},"weekly":{"used_percent":2.5,"window_duration_mins":10080,"resets_at":1797274352}}}`),
		[]byte(`[{"result":{"data":{"json":{"usage_percentage":0.08,"payg_enabled":false,"reset_at":"2027-01-01T00:00:00Z"}}}}]`),
		// Two finite numbers whose difference is not.
		[]byte(`{"data":{"total_credits":1.7e308,"total_usage":-1.7e308}}`),
	}
	for _, path := range fixtures {
		body, err := os.ReadFile(path)
		if err != nil {
			f.Fatal(err)
		}
		bodies = append(bodies, body)
	}
	accepted := map[string]bool{}
	for _, body := range bodies {
		for i, name := range names {
			f.Add(uint8(i), body)
			if _, err := quotaParsers[name](body); err == nil {
				accepted[name] = true
			}
		}
	}
	for _, name := range names {
		if !accepted[name] {
			f.Errorf("%s: no seed is a valid answer, so mutations start from refused input only", name)
		}
	}

	f.Fuzz(func(t *testing.T, which uint8, body []byte) {
		name := names[int(which)%len(names)]
		got, err := quotaParsers[name](body)
		if err != nil {
			return
		}
		if _, err := json.Marshal(got); err != nil {
			t.Fatalf("%s: accepted an answer that cannot be sent on: %v\n%s", name, err, body)
		}
	})
}

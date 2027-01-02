package pi

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

// loginHome is an agent directory with the files given, and a transcript in it.
func loginHome(t *testing.T, files map[string]string) (transcript string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "sessions", "--work--", "2027-01-02_x.jsonl")
}

const madeUpSecret = "made-up-secret-0123456789"

// requireRefusal checks the reason, and that neither the reason nor a returned
// value holds anything from the file.
func requireRefusal(t *testing.T, name string, want loginReason, login string, err error) {
	t.Helper()
	if err != want || login != "" {
		t.Errorf("%s: login %q, err %v; want none and %q", name, login, err, want)
	}
	if err != nil && strings.Contains(err.Error(), madeUpSecret) {
		t.Errorf("%s: the reason holds the secret: %v", name, err)
	}
}

func TestPlanLogin_StoredEntries(t *testing.T) {
	later, before := time.Now().Add(time.Minute).UnixMilli(), time.Now().Add(-time.Second).UnixMilli()
	oauth := func(name string, expires any) string {
		return fmt.Sprintf(`{%q:{"type":"oauth","access":%q,"refresh":"never-read","expires":%v}}`, name, madeUpSecret, expires)
	}
	key := func(name, value string) string { return fmt.Sprintf(`{%q:{"type":"api_key","key":%q}}`, name, value) }
	const read = loginReason("")
	for name, tc := range map[string]struct {
		provider, auth string
		want           loginReason
	}{
		"a Z.ai key":                         {session.ProviderZai, key("zai", madeUpSecret), read},
		"a Kimi key":                         {session.ProviderKimi, key("kimi-coding", madeUpSecret), read},
		"a Kimi sign-in":                     {session.ProviderKimi, oauth("kimi-coding", later), read},
		"with a byte order mark":             {session.ProviderZai, "\ufeff" + key("zai", madeUpSecret), read},
		"beside an entry of an unknown form": {session.ProviderZai, `{"other":[1],"zai":{"type":"api_key","key":"` + madeUpSecret + `","env":{"A":"b"}}}`, read},
		"an expired sign-in":                 {session.ProviderKimi, oauth("kimi-coding", before), reasonExpired},
		"a sign-in without an end":           {session.ProviderKimi, oauth("kimi-coding", "null"), reasonExpired},
		"an end that is no number":           {session.ProviderKimi, oauth("kimi-coding", `"soon"`), reasonLoginUnreadable},
		"a sign-in Pi has not for Z.ai":      {session.ProviderZai, oauth("zai", later), reasonKindUnknown},
		"another kind":                       {session.ProviderZai, `{"zai":{"type":"wallet","key":"` + madeUpSecret + `"}}`, reasonKindUnknown},
		"no kind":                            {session.ProviderZai, `{"zai":{"key":"` + madeUpSecret + `"}}`, reasonKindUnknown},
		"a command":                          {session.ProviderZai, key("zai", "!cat "+madeUpSecret), reasonNotAPlainKey},
		"a variable":                         {session.ProviderZai, key("zai", "$"+madeUpSecret), reasonNotAPlainKey},
		"a variable inside":                  {session.ProviderZai, key("zai", "a${B}"+madeUpSecret), reasonNotAPlainKey},
		"two lines":                          {session.ProviderZai, key("zai", madeUpSecret+"\nX: y"), reasonNotAPlainKey},
		"an empty key":                       {session.ProviderZai, key("zai", ""), reasonNoLogin},
		"only the other region":              {session.ProviderZai, key("zai-coding-cn", madeUpSecret), reasonNoLogin},
		"only the other plan":                {session.ProviderKimi, key("zai", madeUpSecret), reasonNoLogin},
		"the entry is a list":                {session.ProviderZai, `{"zai":["` + madeUpSecret + `"]}`, reasonLoginUnreadable},
		"cut off while Pi writes it":         {session.ProviderZai, key("zai", madeUpSecret)[:30], reasonLoginUnreadable},
		"a provider without a plan":          {session.ProviderOpenAI, key("openai-codex", madeUpSecret), reasonNoProvider},
	} {
		login, addresses, err := PlanLogin(loginHome(t, map[string]string{loginFileName: tc.auth}), tc.provider)
		if tc.want != read {
			requireRefusal(t, name, tc.want, login, err)
		} else if login != madeUpSecret || err != nil || addresses != nil {
			t.Errorf("%s: %q, %v, %v; want the stored login and no address", name, login, addresses, err)
		}
	}
}

func TestPlanLogin_FileAndPlace(t *testing.T) {
	login, _, err := PlanLogin(loginHome(t, nil), session.ProviderZai)
	requireRefusal(t, "no file", reasonNoLogin, login, err)

	big := loginHome(t, map[string]string{loginFileName: `{"zai":{"type":"api_key","key":"k"}}` + strings.Repeat(" ", maxConfigBytes)})
	login, _, err = PlanLogin(big, session.ProviderZai)
	requireRefusal(t, "a file over the limit", reasonLoginUnreadable, login, err)

	// Sessions that PI_CODING_AGENT_SESSION_DIR keeps somewhere else do not show
	// which agent directory is theirs.
	files := map[string]string{loginFileName: `{"zai":{"type":"api_key","key":"k"}}`}
	dir := filepath.Dir(filepath.Dir(filepath.Dir(loginHome(t, files))))
	for _, transcript := range []string{filepath.Join(dir, "x.jsonl"), filepath.Join(dir, "elsewhere", "--work--", "x.jsonl"), "sessions/--work--/x.jsonl", ""} {
		login, _, err = PlanLogin(transcript, session.ProviderZai)
		requireRefusal(t, "a session at "+transcript, reasonNoAgentDir, login, err)
	}
}

func TestPlanLogin_AddressesFromModelsJSON(t *testing.T) {
	auth := `{"zai":{"type":"api_key","key":"` + madeUpSecret + `"}}`
	for name, tc := range map[string]struct {
		models    string
		addresses []string
		want      loginReason
	}{
		"another provider":     {`{"providers":{"ollama":{"baseUrl":"http://localhost:1","headers":{"Authorization":"x"}}}}`, nil, ""},
		"only its own entry":   {`{"providers":{"ollama":{"baseUrl":7},"zai":{"baseUrl":"https://a.test"}}}`, []string{"https://a.test"}, ""},
		"no providers":         {`{}`, nil, ""},
		"the provider's":       {`{"providers":{"zai":{"baseUrl":"https://a.test/v1"}}}`, []string{"https://a.test/v1"}, ""},
		"one of its models'":   {`{"providers":{"zai":{"models":[{"id":"a"},{"id":"b","baseUrl":"https://b.test"}]}}}`, []string{"https://b.test"}, ""},
		"both":                 {`{"providers":{"zai":{"baseUrl":"https://a.test","models":[{"baseUrl":"https://b.test"}]}}}`, []string{"https://a.test", "https://b.test"}, ""},
		"comments and commas":  {"\ufeff{ // mine, not yours\n\"providers\":{\"zai\":{\"baseUrl\":\"https://a.test/,]//x\", },},\n}", []string{"https://a.test/,]//x"}, ""},
		"another header":       {`{"providers":{"zai":{"headers":{"X-Title":"x"}}}}`, nil, ""},
		"a login of its own":   {`{"providers":{"zai":{"headers":{"authorization":"Bearer x"}}}}`, nil, reasonOwnHeader},
		"on a model":           {`{"providers":{"zai":{"models":[{"headers":{"Authorization":"Bearer x"}}]}}}`, nil, reasonOwnHeader},
		"on a built-in model":  {`{"providers":{"zai":{"modelOverrides":{"glm":{"headers":{"X-API-Key":"x"}}}}}}`, nil, reasonOwnHeader},
		"does not parse":       {`{"providers":`, nil, reasonModelsFile},
		"an address of no use": {`{"providers":{"zai":{"baseUrl":7}}}`, nil, reasonModelsFile},
	} {
		login, addresses, err := PlanLogin(loginHome(t, map[string]string{loginFileName: auth, modelsFileName: tc.models}), session.ProviderZai)
		if tc.want != "" {
			requireRefusal(t, name, tc.want, login, err)
		} else if login != madeUpSecret || err != nil || !slices.Equal(addresses, tc.addresses) {
			t.Errorf("%s: %q, %v, %v; want the login and %v", name, login, addresses, err, tc.addresses)
		}
	}
}

// A file that is there and cannot be opened is not a missing one.
func TestPlanLogin_AnUnreadableModelsFileIsNotNoModelsFile(t *testing.T) {
	transcript := loginHome(t, map[string]string{loginFileName: `{"zai":{"type":"api_key","key":"k"}}`})
	if err := os.Mkdir(filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(transcript))), modelsFileName), 0o700); err != nil {
		t.Fatal(err)
	}
	login, _, err := PlanLogin(transcript, session.ProviderZai)
	requireRefusal(t, "models.json is a directory", reasonModelsFile, login, err)
}

// Nothing is written: Pi renews its login, Irrlicht never does.
func TestPlanLogin_ChangesNothing(t *testing.T) {
	files := map[string]string{
		loginFileName:  `{"kimi-coding":{"type":"oauth","access":"a","refresh":"r","expires":1}}`,
		modelsFileName: `{"providers":{}}`,
	}
	transcript := loginHome(t, files)
	dir := filepath.Dir(filepath.Dir(filepath.Dir(transcript)))
	if _, _, err := PlanLogin(transcript, session.ProviderKimi); err != reasonExpired {
		t.Fatalf("err = %v, want %v", err, reasonExpired)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != len(files) {
		t.Fatalf("the directory holds %v (%v), want the two files only", entries, err)
	}
	for name, want := range files {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
			t.Errorf("%s = %q (%v), want it unchanged", name, got, err)
		}
	}
}

// login.go reads the login that Pi has stored for one provider (issue #2396), so
// that the provider can be asked for its plan quota. It is not part of the
// adapter's transcript permission: nothing here runs before the daemon has
// checked the consent row of that provider's quota for Pi.
//
// Read from the package of Pi 1.12.0 (@earendil-works/pi-coding-agent and
// pi-ai), not from its documentation:
//
//   - auth.json in Pi's agent directory holds one entry per provider, and a
//     stored entry wins over the provider's environment variable;
//   - a stored key may be a command that Pi runs, or name a variable. Irrlicht
//     runs and expands nothing, so such a key is no key here;
//   - models.json beside it can send a provider, or one of its models, to
//     another address, or replace the header that carries the login.
//
// Two things leave no trace in a file, and a reading can then be of the stored
// login while the session uses another one: an extension that changes the
// provider in code, and the --api-key option.
//
// Nothing is kept between two calls and nothing is written. Pi renews its own
// login; an expired one is no login until Pi has done so.
package pi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/jsonc"
)

// loginReason is why no login was read. It is a fixed text, so it can be logged.
type loginReason string

func (r loginReason) Error() string { return string(r) }

// What PlanLogin refuses. None of these texts holds anything from the files.
const (
	reasonNoAgentDir      = loginReason("pi-transcript-is-not-in-the-agent-directory")
	reasonNoProvider      = loginReason("pi-has-no-such-plan-provider")
	reasonLoginUnreadable = loginReason("pi-login-file-unreadable")
	reasonNoLogin         = loginReason("pi-has-no-stored-login")
	reasonKindUnknown     = loginReason("pi-login-of-an-unknown-kind")
	reasonNotAPlainKey    = loginReason("pi-key-is-a-command-or-names-a-variable")
	reasonExpired         = loginReason("pi-login-expired")
	reasonModelsFile      = loginReason("pi-models-file-unreadable")
	reasonOwnHeader       = loginReason("pi-models-file-replaces-the-login")
)

// The files in Pi's agent directory.
const (
	loginFileName  = "auth.json"
	modelsFileName = "models.json"
)

// maxConfigBytes bounds one file read. A larger file is unreadable.
const maxConfigBytes = 1 << 20

// signInPlans are the plans that Pi can also sign in to. For the others a stored
// sign-in is of an unknown kind.
var signInPlans = map[string]bool{session.ProviderKimi: true}

// PlanLogin returns the key or access token that Pi has stored for provider, a
// session.Provider* constant, and every address that Pi's models.json gives for
// it, none when it gives none. transcriptPath is the session's, and names the
// agent directory: a session kept in another place than <agent
// directory>/sessions/<project>/ gets no login. The error is one of the fixed
// reasons above.
func PlanLogin(transcriptPath, provider string) (login string, addresses []string, err error) {
	dir, ok := agentDirOf(transcriptPath)
	if !ok {
		return "", nil, reasonNoAgentDir
	}
	name := ""
	for theirs, ours := range planProviders {
		if ours == provider {
			name = theirs
		}
	}
	if name == "" {
		return "", nil, reasonNoProvider
	}
	if login, err = storedLogin(filepath.Join(dir, loginFileName), name, signInPlans[provider], time.Now()); err != nil {
		return "", nil, err
	}
	if addresses, err = configuredAddresses(filepath.Join(dir, modelsFileName), name); err != nil {
		return "", nil, err
	}
	return login, addresses, nil
}

// agentDirOf is the directory that holds the sessions folder of transcriptPath.
func agentDirOf(transcriptPath string) (string, bool) {
	sessions := filepath.Dir(filepath.Dir(transcriptPath))
	return filepath.Dir(sessions), filepath.IsAbs(transcriptPath) && filepath.Base(sessions) == "sessions"
}

// storedLogin reads the entry called name. The other entries stay undecoded.
func storedLogin(path, name string, signIn bool, now time.Time) (string, error) {
	data, err := readConfig(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", reasonNoLogin
	}
	var entries map[string]json.RawMessage
	if err != nil || json.Unmarshal(data, &entries) != nil {
		return "", reasonLoginUnreadable
	}
	raw, ok := entries[name]
	if !ok {
		return "", reasonNoLogin
	}
	var entry struct {
		Type    string  `json:"type"`
		Key     string  `json:"key"`
		Access  string  `json:"access"`
		Expires float64 `json:"expires"` // milliseconds
	}
	if json.Unmarshal(raw, &entry) != nil {
		return "", reasonLoginUnreadable
	}
	switch {
	case entry.Type == "api_key":
		return plainKey(entry.Key)
	case entry.Type == "oauth" && signIn && float64(now.UnixMilli()) < entry.Expires:
		return plainKey(entry.Access)
	case entry.Type == "oauth" && signIn:
		return "", reasonExpired
	}
	return "", reasonKindUnknown
}

// plainKey refuses a value that Pi would not send as it stands: "!command", and
// "$NAME" or "${NAME}" anywhere in it. A space or a control character is not
// part of any key either.
func plainKey(key string) (string, error) {
	switch {
	case key == "":
		return "", reasonNoLogin
	case strings.HasPrefix(key, "!"), strings.ContainsFunc(key, func(r rune) bool { return r == '$' || r <= ' ' || r > '~' }):
		return "", reasonNotAPlainKey
	}
	return key, nil
}

// modelSettings is what models.json can set for a provider, for one of its
// models, and for a model that Pi already knows.
type modelSettings struct {
	BaseURL string            `json:"baseUrl"`
	Headers map[string]string `json:"headers"`
}

// configuredAddresses returns every address models.json gives for the provider
// called name. The other providers stay undecoded. Which model the session uses does not matter: one changed address
// is enough for the caller to refuse. Pi ignores a file that it cannot parse and
// uses its own address; here such a file is refused, because this reader and
// Pi's may not agree on what parses.
func configuredAddresses(path, name string) ([]string, error) {
	data, err := readConfig(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var file struct {
		Providers map[string]json.RawMessage `json:"providers"`
	}
	if err != nil || json.Unmarshal(withoutTrailingCommas(jsonc.Blank(data)), &file) != nil {
		return nil, reasonModelsFile
	}
	raw, ok := file.Providers[name]
	if !ok {
		return nil, nil
	}
	var provider struct {
		modelSettings
		Models         []modelSettings          `json:"models"`
		ModelOverrides map[string]modelSettings `json:"modelOverrides"`
	}
	if json.Unmarshal(raw, &provider) != nil {
		return nil, reasonModelsFile
	}
	all := append([]modelSettings{provider.modelSettings}, provider.Models...)
	for _, override := range provider.ModelOverrides {
		all = append(all, override)
	}
	var addresses []string
	for _, set := range all {
		for header := range set.Headers {
			if strings.EqualFold(header, "Authorization") || strings.EqualFold(header, "x-api-key") {
				return nil, reasonOwnHeader
			}
		}
		if set.BaseURL != "" {
			addresses = append(addresses, set.BaseURL)
		}
	}
	return addresses, nil
}

// withoutTrailingCommas blanks every comma that only white space separates from
// a closing bracket. src holds no comments (jsonc.Blank).
func withoutTrailingCommas(src []byte) []byte {
	out := append([]byte(nil), src...)
	comma, inString := -1, false
	for i := 0; i < len(src); i++ {
		switch c := src[i]; {
		case inString && c == '\\':
			i++
		case c == '"':
			inString, comma = !inString, -1
		case inString, c == ' ', c == '\t', c == '\r', c == '\n':
		case c == ',':
			comma = i
		case (c == '}' || c == ']') && comma >= 0:
			out[comma], comma = ' ', -1
		default:
			comma = -1
		}
	}
	return out
}

// readConfig reads one of Pi's files without its byte order mark, which Pi
// accepts too.
func readConfig(path string) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- a fixed name in the directory of a session that the granted transcript permission found
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxConfigBytes {
		return nil, errors.New("pi: configuration file too large")
	}
	return bytes.TrimPrefix(data, []byte("\ufeff")), nil
}

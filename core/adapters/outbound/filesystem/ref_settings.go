// ref_settings.go reads which labels irrlicht takes over from other programs
// (#2373), from refs.json in the daemon's data directory.
package filesystem

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"irrlicht/core/domain/session"
)

// RefSettingsFile is the name of the settings file in the data directory.
const RefSettingsFile = "refs.json"

// LoadRefPrefixes reads dir/refs.json. Without the file it returns the default
// list. An error comes with no prefix at all: a list that cannot be read takes
// nothing over.
func LoadRefPrefixes(dir string) (session.RefPrefixes, error) {
	path := filepath.Join(dir, RefSettingsFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return session.DefaultRefPrefixes(), nil
	}
	if err != nil {
		return nil, err
	}
	prefixes, err := parseRefPrefixes(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return prefixes, nil
}

func parseRefPrefixes(data []byte) (session.RefPrefixes, error) {
	var settings struct {
		Prefixes *session.RefPrefixes `json:"prefixes"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	// A misspelled key is an error, so it does not pass for the default.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&settings); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more text after the settings")
	}
	if settings.Prefixes == nil {
		return nil, errors.New("no list of prefixes")
	}
	if err := settings.Prefixes.Validate(); err != nil {
		return nil, err
	}
	return *settings.Prefixes, nil
}

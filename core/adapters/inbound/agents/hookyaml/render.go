package hookyaml

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------------------
// rendering
// ---------------------------------------------------------------------------

// renderRegion produces the exact bytes of the marker-delimited region,
// indented to sit inside a block whose own keys are at blockIndent.
func renderRegion(cfg Config, blockIndent int) ([]byte, error) {
	if len(cfg.Entries) == 0 {
		return nil, errors.New("hookyaml: refusing to render an empty region")
	}
	if strings.TrimSpace(cfg.Owner) == "" {
		return nil, errors.New("hookyaml: refusing to render a region with no owner token")
	}
	pad := strings.Repeat(" ", blockIndent)

	var b strings.Builder
	b.WriteString(pad + BeginMarker(cfg.Owner) + "\n")
	for _, e := range cfg.Entries {
		if !isPlainKey(e.Event) {
			return nil, fmt.Errorf("hookyaml: %q is not a plain YAML key", e.Event)
		}
		if e.Command == "" {
			return nil, fmt.Errorf("hookyaml: %q has an empty command", e.Event)
		}
		b.WriteString(pad + e.Event + ":\n")
		b.WriteString(pad + "  - command: " + Quote(e.Command) + "\n")
		if e.TimeoutSeconds > 0 {
			b.WriteString(pad + "    timeout: " + strconv.Itoa(e.TimeoutSeconds) + "\n")
		}
	}
	b.WriteString(pad + EndMarker(cfg.Owner) + "\n")
	return []byte(b.String()), nil
}

// renderOwnedRegion produces the region for the case where irrlicht creates
// the block: markers at column 0, with the block key line and the entries
// between them, so uninstall takes the key away with everything else.
func renderOwnedRegion(cfg Config) ([]byte, error) {
	if !isPlainKey(cfg.BlockKey) {
		return nil, fmt.Errorf("hookyaml: %q is not a plain YAML key", cfg.BlockKey)
	}
	inner, err := renderRegion(cfg, defaultBlockIndent)
	if err != nil {
		return nil, err
	}
	// renderRegion's own markers are indented to sit inside a block; strip
	// them and re-emit at column 0 around the key. Slicing its output rather
	// than rebuilding the entries keeps ONE renderer for the entry lines.
	body := strings.TrimSuffix(string(inner), strings.Repeat(" ", defaultBlockIndent)+EndMarker(cfg.Owner)+"\n")
	body = strings.TrimPrefix(body, strings.Repeat(" ", defaultBlockIndent)+BeginMarker(cfg.Owner)+"\n")

	var b strings.Builder
	b.WriteString(BeginMarker(cfg.Owner) + "\n")
	b.WriteString(cfg.BlockKey + ":\n")
	b.WriteString(body)
	b.WriteString(EndMarker(cfg.Owner) + "\n")
	return []byte(b.String()), nil
}

// Quote renders s as a YAML double-quoted scalar.
//
// Double-quoted rather than single-quoted or plain, because it is the only
// YAML scalar style with a defined escape for every byte: the command embeds
// an absolute filesystem path the user chose, and a path containing a quote, a
// backslash, a `#` or a leading `-` must not be able to end the scalar or turn
// the line into a comment or a sequence item.
func Quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				b.WriteString(fmt.Sprintf(`\x%02x`, r))
				continue
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// isPlainKey reports whether s is an unquoted YAML key made only of
// characters that carry no YAML meaning. `.` is included because hermes'
// own config schema has dotted keys ("no CLI support due to dots in keys",
// hermes_cli/config.py) and refusing them would refuse a real config.
func isPlainKey(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := c == '_' || c == '-' || c == '.' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !ok {
			return false
		}
	}
	return true
}

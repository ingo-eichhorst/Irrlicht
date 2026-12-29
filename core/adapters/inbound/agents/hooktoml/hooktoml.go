// Package hooktoml implements comment-preserving read-modify-write for a
// narrow, purpose-built set of TOML edits: appending/upgrading/removing ONE
// sentinel-tagged [[hooks]] array-of-tables entry (this file), and setting
// true or deleting ONE top-level scalar (scalar.go). It is hookjson's sibling
// for TOML (issue #1718), not a general TOML merge engine.
//
// mistral-vibe's hooks.toml holds exactly one hook entry this daemon
// installs (post_agent_turn before Vibe 2.21.0, post_agent from it, #2171),
// and its config.toml's enable_experimental_hooks is exactly one boolean gate
// the older entry cannot fire without, and which the newer Vibe no longer
// reads (so it is deleted rather than set false) — so a general
// nested-structure differ (hookjson's shape, built for Claude Code's
// event -> matcher-group -> entry nesting shared by claudecode/codex/
// gemini-cli) would be solving a problem this adapter does not have. Per
// AGENTS.md's rule ("code that emits bytes from a structural diff gets a
// property test"), this package earns the same property-test treatment
// hookjson's splicer does (property_test.go), scoped to the two structural
// axes it actually varies: appending/upgrading/removing a sentinel-tagged
// array-of-tables block, and setting/deleting a sentinel-free top-level
// scalar.
//
// The strategy mirrors hookjson's: never re-serialize what did not change.
// Both operations work as byte-range edits over the ORIGINAL file, computed
// by a purpose-built line-oriented scanner rather than a general TOML
// parser — core/go.mod carries no TOML dependency and none is added here.
// A read-modify-marshal through a generic TOML encoder is exactly the
// "cost of this ticket" #1718 exists to avoid: it would delete the user's
// comments the same way json.MarshalIndent over a bare map did before
// hookjson existed.
//
// A MULTI-LINE ARRAY is modelled (issue #1753); a triple-quoted string, an
// unterminated single-line string and a multi-line inline table are not, and
// make the scanner refuse the WHOLE document rather than guess. The
// multi-line array had to move from the second list to the first because it
// is not exotic at all: mistral-vibe's OWN writer emits them — twelve in the
// config.toml measured when #1753 was filed — so refusing them meant refusing
// every realistic user config, with the hooks permission still reading
// `granted` and no hook ever firing. Modelling one costs a single integer of
// state carried across lines (see scanDocument): a logical line continues
// while its bracket depth is above zero, and NOTHING inside it is classified
// as a header, a comment or a key.
//
// Unlike hookjson, which falls back to a lossy whole-document re-encode when
// a splice is not safe, there is no safe fallback encoder here: a generic
// map[string]interface{}-style TOML dump is precisely the read-modify-marshal
// this package exists to avoid, so it is never reached for as a fallback.
// "Cannot splice safely" therefore means "do not write," not "write something
// worse" — refusing an install into an exotic hand-crafted hooks.toml is the
// safe direction; a corrupted one is not. What #1753 changed is WHICH
// documents land in that bucket, not what happens to the ones that do — and
// for those, the refusal now names the file and the line (UnsafeConstructError)
// so the "granted but NOT applied, because …" the wizards already render
// (#1362) points at something the user can act on.
package hooktoml

import (
	"bytes"
	"encoding/json"
	"os"
	"strconv"
	"strings"
)

// --- reading/writing ---

func readOrEmpty(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return data, nil
}

func spliceReplace(orig []byte, start, end int, replacement []byte) []byte {
	out := make([]byte, 0, len(orig)-(end-start)+len(replacement))
	out = append(out, orig[:start]...)
	out = append(out, replacement...)
	out = append(out, orig[end:]...)
	return out
}

// appendBlock adds block after orig's existing content, separated by
// exactly one blank line (two newlines) — and never rewrites a single byte
// of orig, only adds. That is a deliberate simplification versus hookjson's
// exact separator arithmetic: TOML array-of-tables entries need no comma or
// other separator between them (each [[header]] is self-delimiting), so
// there is no `,,`-shaped defect class to guard against here, and the only
// cost of the simplification is cosmetic — a file that already ended in
// blank lines gains one more rather than being trimmed to exactly one.
func appendBlock(orig, block []byte) []byte {
	if len(orig) == 0 {
		return block
	}
	out := make([]byte, 0, len(orig)+2+len(block))
	out = append(out, orig...)
	if out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	out = append(out, '\n')
	out = append(out, block...)
	return out
}

// Quote renders s as a TOML basic string. TOML basic-string escaping
// matches JSON's for every character this package's own installers ever
// produce (backslash, double quote, control characters) — TOML additionally
// permits a literal tab unescaped, which JSON does not, but escaping one is
// still legal TOML, so encoding a superset of what is required stays safe,
// never wrong. HTML-escaping is turned off for the same reason hookjson's
// encodeValue turns it off: the beacon command this package renders
// contains a bare `>` (`>/dev/null`) and `||`, and an unescaped rendering
// reads as the shell wrote it rather than as >.
func Quote(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	// Encode on a string never errors.
	_ = enc.Encode(s)
	return strings.TrimRight(buf.String(), "\n")
}

// --- [[hooks]]-shaped array-of-tables operations ---

// HookConfig describes one adapter's [[hooks]]-array install to this
// package. Every field is required.
type HookConfig struct {
	// Path is the TOML file holding the [[hooks]] array — mistral-vibe's
	// $VIBE_HOME/hooks.toml.
	Path string

	// Sentinel is the substring that identifies an irrlicht-managed
	// [[hooks]] block: any block whose raw text contains it is treated as
	// ours, so a caller needs no field-level parsing to recognize an
	// existing install — mirroring hookjson's identical technique for its
	// own sentinel, folded into the "command" field's own value rather
	// than declared separately.
	Sentinel string

	// Entry renders the canonical [[hooks]] block to install: starting
	// with "[[hooks]]\n", ending with exactly one trailing "\n", every
	// value TOML-quoted via Quote. Called fresh per call so no caller
	// can share or mutate a cached rendering.
	Entry func() []byte

	// IsCanonical reports whether an existing sentinel-bearing block's raw
	// bytes are already the current form. A sentinel-bearing block that is
	// not canonical is rewritten in place by Entry(), never duplicated.
	IsCanonical func(section []byte) bool

	// WriteFile persists the edited file.
	WriteFile func(path string, data []byte) error
}

// findOurBlock returns the sentinel-bearing [[hooks]] section, if any.
func findOurBlock(orig []byte, sections []section, sentinel string) (section, []byte, bool) {
	for _, s := range sections {
		if s.kind != 2 || s.name != "hooks" {
			continue
		}
		body := orig[s.start:s.end]
		if bytes.Contains(body, []byte(sentinel)) {
			return s, body, true
		}
	}
	return section{}, nil, false
}

// EnsureInstalled merges cfg's [[hooks]] block into the file at cfg.Path,
// creating it if absent. Returns whether the file was modified.
func EnsureInstalled(cfg HookConfig) (bool, error) {
	orig, err := readOrEmpty(cfg.Path)
	if err != nil {
		return false, err
	}
	sections, err := scanSections(cfg.Path, orig)
	if err != nil {
		return false, err
	}
	if s, body, found := findOurBlock(orig, sections, cfg.Sentinel); found {
		if cfg.IsCanonical(body) {
			return false, nil
		}
		out := spliceReplace(orig, s.start, s.end, cfg.Entry())
		return true, cfg.WriteFile(cfg.Path, out)
	}
	out := appendBlock(orig, cfg.Entry())
	return true, cfg.WriteFile(cfg.Path, out)
}

// Uninstall removes cfg's sentinel-bearing [[hooks]] block from the file at
// cfg.Path, leaving every other block and every other byte untouched.
// Returns whether the file was modified.
func Uninstall(cfg HookConfig) (bool, error) {
	orig, err := readOrEmpty(cfg.Path)
	if err != nil {
		return false, err
	}
	if len(orig) == 0 {
		return false, nil
	}
	sections, err := scanSections(cfg.Path, orig)
	if err != nil {
		return false, err
	}
	s, _, found := findOurBlock(orig, sections, cfg.Sentinel)
	if !found {
		return false, nil
	}
	out := make([]byte, 0, len(orig)-(s.end-s.start))
	out = append(out, orig[:s.start]...)
	out = append(out, orig[s.end:]...)
	return true, cfg.WriteFile(cfg.Path, out)
}

// Inspect reports, without writing anything, whether cfg's sentinel-bearing
// block is present and — if present — whether it is canonical. The
// building block for an adapter's read-only Verify (issue #1372).
func Inspect(cfg HookConfig) (present, canonical bool, err error) {
	orig, err := readOrEmpty(cfg.Path)
	if err != nil {
		return false, false, err
	}
	sections, err := scanSections(cfg.Path, orig)
	if err != nil {
		return false, false, err
	}
	_, body, found := findOurBlock(orig, sections, cfg.Sentinel)
	if !found {
		return false, false, nil
	}
	return true, cfg.IsCanonical(body), nil
}

// HasAnyHooksBlock reports whether the file at path holds at least one
// [[hooks]] block, ours or not — what an uninstaller consults to decide
// whether it is safe to also clear the experimental-hooks gate: a user's
// OWN hand-written [[hooks]] entries still need that gate held true, so it
// must be cleared only when hooks.toml ends up with none at all.
func HasAnyHooksBlock(path string) (bool, error) {
	orig, err := readOrEmpty(path)
	if err != nil {
		return false, err
	}
	sections, err := scanSections(path, orig)
	if err != nil {
		return false, err
	}
	for _, s := range sections {
		if s.kind == 2 && s.name == "hooks" {
			return true, nil
		}
	}
	return false, nil
}

// HookBlocks reads the file at path and returns the raw bytes of every
// `[[hooks]]` block it contains, in file order — ours and anyone else's
// alike. An absent file reads as zero blocks, not an error: that is the
// ordinary "nothing installed yet" state, the same convention every other
// read-only function in this package follows.
//
// This is the seam contracttesting's #1178 contract (issue #1178, widened
// for TOML in #1734) consumes as HookInstaller.ReadEntries — it exists
// because hooktoml has no "parse to a generic structure" phase a seam could
// otherwise plug a traversal into (see the package doc): the file is never
// decoded into anything but byte ranges, so the READ step itself is what a
// caller outside this package needs, not a traversal over a structure this
// package does not produce. It shares scanSections with every writer in this
// file, so it refuses (ErrUnsafe) on exactly what they refuse on — in
// particular an unterminated single-line string inside a block reads as
// "cannot scan this document" rather than as a block silently missing its
// command field, which is the distinction
// core/internal/contracttesting/hook_endpoint_toml_test.go's
// TestReferenceTOMLReadEntries_RejectsUnterminatedCommand exists to pin for a
// reference installer and this function inherits for free.
func HookBlocks(path string) ([][]byte, error) {
	orig, err := readOrEmpty(path)
	if err != nil {
		return nil, err
	}
	sections, err := scanSections(path, orig)
	if err != nil {
		return nil, err
	}
	var blocks [][]byte
	for _, s := range sections {
		if s.kind == 2 && s.name == "hooks" {
			blocks = append(blocks, orig[s.start:s.end])
		}
	}
	return blocks, nil
}

// FieldValue extracts a `key = "value"` assignment's decoded string value
// from fragment — typically one block HookBlocks returned — scanning line by
// line and respecting the same backslash-escape and comment-stripping rules
// every writer in this package already uses (lineSafety), so it decodes
// exactly what Quote encoded. Returns ("", false) when key is absent from
// fragment or its value is not a plain double-quoted single-line string.
//
// The seam's HookInstaller.EndpointOfRaw is the intended caller: extracting
// a field back out of raw TOML text is the same operation IsCanonical
// already performs by whole-block comparison, applied to one named field
// instead of the whole block.
func FieldValue(fragment []byte, key string) (string, bool) {
	for _, raw := range bytes.Split(fragment, []byte("\n")) {
		stripped := stripComment(raw)
		line := bytes.TrimSpace(stripped)
		k, v, ok := bytes.Cut(line, []byte("="))
		if !ok || string(bytes.TrimSpace(k)) != key {
			continue
		}
		return unquoteBasicString(bytes.TrimSpace(v))
	}
	return "", false
}

// unquoteBasicString decodes a TOML basic ("...") string, ignoring any
// trailing comment already stripped by lineSafety — the same decode
// vibe/config.go's tomlString hand-rolls for a single known key, generalized
// here to any fragment this package is asked to read a field out of.
func unquoteBasicString(v []byte) (string, bool) {
	if len(v) == 0 || v[0] != '"' {
		return "", false
	}
	p, err := strconv.QuotedPrefix(string(v))
	if err != nil {
		return "", false
	}
	s, err := strconv.Unquote(p)
	if err != nil {
		return "", false
	}
	return s, true
}

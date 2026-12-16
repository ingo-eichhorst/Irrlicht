package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"

	"irrlicht/tools/onboarding-factory/internal/shard"
)

// Per-agent version data (#2228), kept in replaydata/agents/scenarios.json's
// meta beside min_versions, the existing per-agent version map:
//
//	"release_sources":   {"<agent>": {"kind": "npm", "id": "@opencode/cli", "major": "2.x"}}
//	"verified_versions": {"<agent>": "2.1.4"}
//
// release_sources says where an agent's newest release is read; major narrows
// a package that ships more than one matrix column (mistral-vibe and
// mistral-vibe-v3 are both PyPI's mistral-vibe). verified_versions is the last
// version the agent's committed cells were verified against. An agent with no
// verified_versions key has never been verified, and that absence is valid.
// Both maps are written by `of agent update --release-source/--verified-version`
// and checked by `of validate`, through the same checks below.
const (
	metaReleaseSources   = "release_sources"
	metaVerifiedVersions = "verified_versions"
	releaseKindNone      = "none"
)

// versionPattern is the shape of a version after the rig's strips: 2 to 4
// numeric parts, then an optional -prerelease or +build suffix. It is
// CLI_VERSION_RE in tools/onboarding-factory/scripts/lib/cli-version.sh, and
// TestVersionPatternMatchesTheShellResolver keeps the two equal.
const versionPattern = `^[0-9]+(\.[0-9]+){1,3}([-+][0-9A-Za-z.-]+)?$`

var (
	versionRe = regexp.MustCompile(versionPattern)
	majorRe   = regexp.MustCompile(`^[0-9]+\.x$`)
	// releaseIDRe is the id shape per package kind. "none" has no entry: it
	// takes no id at all.
	releaseIDRe = map[string]*regexp.Regexp{
		"npm":    regexp.MustCompile(`^(@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*$`),
		"pypi":   regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`),
		"github": regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`),
		"brew":   regexp.MustCompile(`^[a-z0-9][a-z0-9@+._/-]*$`),
	}
)

// releaseKinds lists the accepted kinds, for messages.
func releaseKinds() string {
	kinds := make([]string, 0, len(releaseIDRe)+1)
	for k := range releaseIDRe {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	return strings.Join(append(kinds, releaseKindNone), ", ")
}

// releaseSource is one meta.release_sources entry.
type releaseSource struct {
	Kind  string `json:"kind"`
	ID    string `json:"id,omitempty"`
	Major string `json:"major,omitempty"`
}

// check returns why src is not a valid release source, or nil.
func (src releaseSource) check() error {
	if src.Kind == releaseKindNone {
		if src.ID != "" || src.Major != "" {
			return fmt.Errorf("kind none takes no id or major")
		}
		return nil
	}
	idRe, ok := releaseIDRe[src.Kind]
	if !ok {
		return fmt.Errorf("unknown kind %q (want one of %s)", src.Kind, releaseKinds())
	}
	if src.ID == "" {
		return fmt.Errorf("kind %q needs an id", src.Kind)
	}
	if !idRe.MatchString(src.ID) {
		return fmt.Errorf("id %q is not a %s package id", src.ID, src.Kind)
	}
	if src.Major != "" && !majorRe.MatchString(src.Major) {
		return fmt.Errorf("major %q is not <N>.x", src.Major)
	}
	return nil
}

// parseReleaseSource reads --release-source's kind:id[@major] spelling, or the
// bare word "none". major is what follows the LAST "@", unless that "@" opens
// the id: a scoped npm package is "@scope/name", so "npm:@opencode/cli@2.x" is
// id "@opencode/cli" with major "2.x", and "npm:@deepseek-ai/dsh" has no major.
func parseReleaseSource(s string) (releaseSource, error) {
	var src releaseSource
	if s == releaseKindNone {
		src.Kind = releaseKindNone
		return src, nil
	}
	kind, rest, ok := strings.Cut(s, ":")
	if !ok {
		return src, fmt.Errorf("release source %q is not kind:id[@major] or none", s)
	}
	src.Kind, src.ID = kind, rest
	if at := strings.LastIndex(rest, "@"); at > 0 {
		src.ID, src.Major = rest[:at], rest[at+1:]
	}
	if err := src.check(); err != nil {
		return src, fmt.Errorf("release source %q: %w", s, err)
	}
	return src, nil
}

// checkVerifiedVersion returns why v is not a version, or nil.
func checkVerifiedVersion(v string) error {
	if !versionRe.MatchString(v) {
		return fmt.Errorf("%q is not a version (want %s)", v, versionPattern)
	}
	return nil
}

// validateVersionMeta is `of validate`'s check of the two maps. Input it cannot
// read is a finding, never a skip: a misspelt "major" decoded leniently would
// read as "no constraint", which is the wrong answer stated quietly.
func validateVersionMeta(repoRoot string, add func(path, msg string)) {
	b, err := os.ReadFile(shard.File(repoRoot))
	if err != nil {
		return // validateCatalog reports an unreadable catalog
	}
	var doc struct {
		Meta json.RawMessage `json:"meta"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return // validateCatalog reports a catalog that is not JSON
	}
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(doc.Meta, &meta); err != nil {
		add(catalogRelPath, fmt.Sprintf("meta is not a JSON object: %v", err))
		return
	}
	columns := map[string]bool{}
	for _, a := range shard.Agents(repoRoot) {
		columns[a] = true
	}
	check := func(key string, entry func(raw json.RawMessage) error) {
		raw, ok := meta[key]
		if !ok {
			return
		}
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			add(catalogRelPath, fmt.Sprintf("meta.%s is not an object keyed by agent: %v", key, err))
			return
		}
		for agent, v := range entries {
			loc := fmt.Sprintf("meta.%s[%q]", key, agent)
			if !columns[agent] {
				add(catalogRelPath, loc+": not a matrix column (see meta.min_versions)")
			}
			if err := entry(v); err != nil {
				add(catalogRelPath, loc+": "+err.Error())
			}
		}
	}
	check(metaReleaseSources, func(raw json.RawMessage) error {
		_, err := decodeReleaseSource(raw)
		return err
	})
	check(metaVerifiedVersions, func(raw json.RawMessage) error {
		var v string
		if json.Unmarshal(raw, &v) != nil {
			return fmt.Errorf("%s is not a string", raw)
		}
		return checkVerifiedVersion(v)
	})
}

// decodeReleaseSource reads one entry strictly: it must be an object, carry no
// field but kind/id/major, and pass check.
func decodeReleaseSource(raw json.RawMessage) (releaseSource, error) {
	var src releaseSource
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' {
		return src, fmt.Errorf("%s is not an object {kind, id, major}", raw)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&src); err != nil {
		return src, err
	}
	return src, src.check()
}

// versionMetaEdit is what one `of agent update` writes into the two maps; nil
// leaves a map alone.
type versionMetaEdit struct {
	source   *releaseSource
	verified *string
}

// parseVersionMetaFlags checks --release-source and --verified-version before
// runAgentUpdate writes anything: the verb can write three files, and a bad
// value must leave all three untouched. Both need a registered column, since
// `of validate` rejects a key that is not one.
func parseVersionMetaFlags(fs *flag.FlagSet, repoRoot, id, source, verified string, stderr io.Writer) (versionMetaEdit, int) {
	var edit versionMetaEdit
	if !flagPassed(fs, "release-source") && !flagPassed(fs, "verified-version") {
		return edit, exitOK
	}
	if !agentColumnRegistered(repoRoot, id) {
		fmt.Fprintf(stderr, "of agent update: %q is not an onboarded column (see replaydata/agents/scenarios.json meta.min_versions; use `of agent add` for a new one)\n", id)
		return edit, exitFail
	}
	if flagPassed(fs, "release-source") {
		src, err := parseReleaseSource(source)
		if err != nil {
			fmt.Fprintf(stderr, "of agent update: %v\n", err)
			return edit, exitFail
		}
		edit.source = &src
	}
	if flagPassed(fs, "verified-version") {
		if err := checkVerifiedVersion(verified); err != nil {
			fmt.Fprintf(stderr, "of agent update: --verified-version %v\n", err)
			return edit, exitFail
		}
		edit.verified = &verified
	}
	return edit, exitOK
}

// writeVersionMeta sets id's entries in the two maps and rewrites the catalog,
// preserving the rest of meta. It refuses a map it cannot read rather than
// replace it.
func writeVersionMeta(repoRoot, id string, edit versionMetaEdit) error {
	if edit.source == nil && edit.verified == nil {
		return nil
	}
	cat, err := loadWriteCatalog(repoRoot)
	if err != nil {
		return err
	}
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(cat.Meta, &meta); err != nil {
		return fmt.Errorf("meta is not a JSON object: %w", err)
	}
	set := func(key string, v any) error {
		entries := map[string]json.RawMessage{}
		if raw, ok := meta[key]; ok {
			if err := json.Unmarshal(raw, &entries); err != nil {
				return fmt.Errorf("meta.%s is not an object keyed by agent (fix it before writing): %w", key, err)
			}
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		entries[id] = b
		if meta[key], err = json.Marshal(entries); err != nil {
			return err
		}
		return nil
	}
	if edit.source != nil {
		if err := set(metaReleaseSources, edit.source); err != nil {
			return err
		}
	}
	if edit.verified != nil {
		if err := set(metaVerifiedVersions, *edit.verified); err != nil {
			return err
		}
	}
	if cat.Meta, err = json.Marshal(meta); err != nil {
		return err
	}
	return writeJSONFileAtomic(shard.File(repoRoot), cat)
}

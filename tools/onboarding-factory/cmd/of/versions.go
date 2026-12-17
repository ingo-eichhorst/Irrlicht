package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"regexp"
	"slices"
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
	// takes no id at all. A brew id carries at most one "@", and only as a
	// versioned formula's suffix (node@20, python@3.12), so the "@" must be
	// followed by one: "pkg@" and "pkg@@" are refused (#2228 review).
	releaseIDRe = map[string]*regexp.Regexp{
		"npm":    regexp.MustCompile(`^(@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*$`),
		"pypi":   regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`),
		"github": regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`),
		"brew":   regexp.MustCompile(`^[a-z0-9][a-z0-9+._/-]*(@[a-z0-9][a-z0-9+._-]*)?$`),
	}
)

// releaseKinds lists the accepted kinds, for messages.
func releaseKinds() string {
	return strings.Join(append(slices.Sorted(maps.Keys(releaseIDRe)), releaseKindNone), ", ")
}

// releaseSource is one meta.release_sources entry.
type releaseSource struct {
	Kind  string `json:"kind"`
	ID    string `json:"id,omitempty"`
	Major string `json:"major,omitempty"`
}

// check returns why src is not a valid release source, or nil. idHint is
// appended to a refused id: the caller passes the hint that fits where src was
// spelt (see majorHint), because the flag and the catalog spell a major
// constraint differently.
func (src releaseSource) check(idHint string) error {
	if src.Kind == releaseKindNone {
		return src.checkNone()
	}
	idRe, ok := releaseIDRe[src.Kind]
	if !ok {
		return fmt.Errorf("unknown kind %q (want one of %s)", src.Kind, releaseKinds())
	}
	if src.ID == "" {
		return fmt.Errorf("kind %q needs an id", src.Kind)
	}
	if !idRe.MatchString(src.ID) {
		return fmt.Errorf("id %q is not a %s package id%s", src.ID, src.Kind, idHint)
	}
	if src.Major != "" && !majorRe.MatchString(src.Major) {
		return fmt.Errorf("major %q is not <N>.x", src.Major)
	}
	return nil
}

// checkNone: kind none declares that there is no machine-readable source, so
// it carries nothing else.
func (src releaseSource) checkNone() error {
	if src.ID != "" || src.Major != "" {
		return fmt.Errorf("kind none takes no id or major")
	}
	return nil
}

// How a major constraint is spelt in each place a release source is read:
// --release-source's kind:id@<N>.x, and a meta.release_sources entry's own
// "major" field.
const (
	flagMajorSpelling  = "is written @<N>.x"
	entryMajorSpelling = `goes in the "major" field, as <N>.x`
)

// majorHint explains an id refused for an "@" past its first character, in
// the spelling of the place src was read from: on the flag, parseReleaseSource
// splits a major off only when it is <N>.x, so "opencode-ai@2" reaches the id
// check whole. When a major is already set ("a@b@1.x"), the id is wrong on its
// own, and there is no hint (#2228 review).
func majorHint(src releaseSource, spelling string) string {
	if src.Major == "" && strings.LastIndex(src.ID, "@") > 0 {
		return " (a major constraint " + spelling + ")"
	}
	return ""
}

// parseReleaseSource reads --release-source's kind:id[@major] spelling, or the
// bare word "none". major is what follows the LAST "@" when that is a <N>.x
// constraint; otherwise the "@" belongs to the id. So "npm:@opencode/cli@2.x"
// is id "@opencode/cli" with major "2.x", "npm:@deepseek-ai/dsh" has no major,
// and "brew:node@20" is the versioned formula node@20, which `of validate`
// accepts too. A malformed constraint ("npm:pkg@2", "npm:pkg@", "brew:pkg@")
// stays in the id, where the kind's id shape refuses it (TestParseReleaseSource's
// bad cases run all three shapes).
func parseReleaseSource(s string) (releaseSource, error) {
	var src releaseSource
	if s == releaseKindNone {
		src.Kind = releaseKindNone
		return src, nil
	}
	kind, rest, ok := strings.Cut(s, ":")
	if !ok || kind == releaseKindNone {
		return src, fmt.Errorf("release source %q is not kind:id[@major] or the bare word none", s)
	}
	src.Kind, src.ID = kind, rest
	if at := strings.LastIndex(rest, "@"); at > 0 && majorRe.MatchString(rest[at+1:]) {
		src.ID, src.Major = rest[:at], rest[at+1:]
	}
	if err := src.check(majorHint(src, flagMajorSpelling)); err != nil {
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

// allowedMetaKeys is the catalog meta's key set: every key a reader consumes
// (grepped for #2228: shard.Meta's min_versions and transcript_extensions,
// scripts/lib/completeness-check.sh's ends_unsettled, internal/desktopresults'
// resultsSwitch, and the two maps here). A key outside it is a finding, so a misspelt map name
// ("verified_version") is reported rather than read as an absent map. A new
// meta key is added here, the way a new scenario field joins
// allowedScenarioKeys.
var allowedMetaKeys = map[string]bool{
	"ends_unsettled": true, "min_versions": true, "transcript_extensions": true,
	"required_execution_profiles_by_agent": true,
	metaReleaseSources:                     true, metaVerifiedVersions: true,
}

// validateCatalogMeta is `of validate`'s check of the catalog meta: its key set
// and the two version maps. validateCatalog passes in the meta it decoded, so
// the catalog is read once. Input it cannot read is a finding, never a skip: a
// misspelt "major" decoded leniently would read as "no constraint", which is
// the wrong answer stated quietly. An absent meta is left alone, as before
// #2228: it registers no column, so there is nothing to check against.
func validateCatalogMeta(raw json.RawMessage, add func(path, msg string)) {
	if len(raw) == 0 {
		return
	}
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(raw, &meta); err != nil || meta == nil {
		add(catalogRelPath, fmt.Sprintf("meta is not a JSON object: %s", raw))
		return
	}
	for _, k := range slices.Sorted(maps.Keys(meta)) {
		if !allowedMetaKeys[k] {
			add(catalogRelPath, fmt.Sprintf("meta has unexpected key %q (allowed: %s)", k, strings.Join(slices.Sorted(maps.Keys(allowedMetaKeys)), ", ")))
		}
	}
	// The matrix columns are min_versions' keys (shard.Agents reads the same
	// map). One it cannot read leaves no columns, so every key below is
	// reported as not a column rather than accepted.
	var columns map[string]json.RawMessage
	_ = json.Unmarshal(meta["min_versions"], &columns)
	checkAgentMap(meta, metaReleaseSources, columns, add, func(raw json.RawMessage) error {
		_, err := decodeReleaseSource(raw)
		return err
	})
	checkAgentMap(meta, metaVerifiedVersions, columns, add, func(raw json.RawMessage) error {
		var v string
		if json.Unmarshal(raw, &v) != nil {
			return fmt.Errorf("%s is not a string", raw)
		}
		return checkVerifiedVersion(v)
	})
}

// checkAgentMap checks one per-agent map, meta[key], when it is present: it is
// an object, each key is a matrix column, and each value passes entry.
func checkAgentMap(meta map[string]json.RawMessage, key string, columns map[string]json.RawMessage, add func(path, msg string), entry func(raw json.RawMessage) error) {
	raw, ok := meta[key]
	if !ok {
		return
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
		add(catalogRelPath, fmt.Sprintf("meta.%s is not an object keyed by agent: %s", key, raw))
		return
	}
	for agent, v := range entries {
		loc := fmt.Sprintf("meta.%s[%q]", key, agent)
		if _, ok := columns[agent]; !ok {
			add(catalogRelPath, loc+": not a matrix column (see meta.min_versions)")
		}
		if err := entry(v); err != nil {
			add(catalogRelPath, loc+": "+err.Error())
		}
	}
}

// releaseSourceFields is an entry's exact key set. The keys are compared as
// written: encoding/json matches struct fields case-insensitively, even under
// DisallowUnknownFields, so a "Major" would decode as major for Go and read as
// absent for a case-sensitive reader such as jq (#2228 review).
var releaseSourceFields = map[string]bool{"kind": true, "id": true, "major": true}

// decodeReleaseSource reads one entry strictly: it must be an object, carry no
// key but kind/id/major spelled exactly so, and pass check.
func decodeReleaseSource(raw json.RawMessage) (releaseSource, error) {
	var src releaseSource
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return src, fmt.Errorf("%s is not an object {kind, id, major}", raw)
	}
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		if !releaseSourceFields[k] {
			return src, fmt.Errorf("unknown field %q (allowed: %s)", k, strings.Join(slices.Sorted(maps.Keys(releaseSourceFields)), ", "))
		}
	}
	if err := json.Unmarshal(raw, &src); err != nil {
		return src, err
	}
	return src, src.check(majorHint(src, entryMajorSpelling))
}

// versionMetaEdit is what one `of agent update` writes into the two maps; nil
// leaves a map alone.
type versionMetaEdit struct {
	source   *releaseSource
	verified *string
}

// notAColumnError is the refusal for an id that is no matrix column, shared by
// every `of agent update` path that needs a registered column.
func notAColumnError(id string) error {
	return fmt.Errorf("%q is not an onboarded column (see replaydata/agents/scenarios.json meta.min_versions; use `of agent add` for a new one)", id)
}

// passedString returns v when the flag name was passed on the command line, and
// nil otherwise.
func passedString(fs *flag.FlagSet, name string, v *string) *string {
	if flagPassed(fs, name) {
		return v
	}
	return nil
}

// parseVersionMetaFlags checks --release-source and --verified-version (nil
// when not passed) before runAgentUpdate writes anything: the verb can write
// three files, and a bad value must leave all three untouched. Both need a
// registered column, since `of validate` rejects a key that is not one.
func parseVersionMetaFlags(repoRoot, id string, source, verified *string) (versionMetaEdit, error) {
	var edit versionMetaEdit
	if source == nil && verified == nil {
		return edit, nil
	}
	if !agentColumnRegistered(repoRoot, id) {
		return edit, notAColumnError(id)
	}
	if source != nil {
		src, err := parseReleaseSource(*source)
		if err != nil {
			return edit, err
		}
		edit.source = &src
	}
	if verified != nil {
		if err := checkVerifiedVersion(*verified); err != nil {
			return edit, fmt.Errorf("--verified-version %w", err)
		}
		edit.verified = verified
	}
	return edit, nil
}

// writeVersionMeta sets id's entries in the two maps and rewrites the catalog,
// preserving the rest of meta.
func writeVersionMeta(repoRoot, id string, edit versionMetaEdit) error {
	if edit.source == nil && edit.verified == nil {
		return nil
	}
	cat, err := loadWriteCatalog(repoRoot)
	if err != nil {
		return err
	}
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(cat.Meta, &meta); err != nil || meta == nil {
		return fmt.Errorf("meta is not a JSON object: %s", cat.Meta)
	}
	if edit.source != nil {
		err = setAgentEntry(meta, metaReleaseSources, id, edit.source)
	}
	if err == nil && edit.verified != nil {
		err = setAgentEntry(meta, metaVerifiedVersions, id, *edit.verified)
	}
	if err != nil {
		return err
	}
	if cat.Meta, err = json.Marshal(meta); err != nil {
		return err
	}
	return writeJSONFileAtomic(shard.File(repoRoot), cat)
}

// setAgentEntry sets meta[key][id] to v. A map it cannot read is refused, not
// replaced; that includes a JSON null, which decodes to a nil map without an
// error and would otherwise panic on the assignment.
func setAgentEntry(meta map[string]json.RawMessage, key, id string, v any) error {
	entries := map[string]json.RawMessage{}
	if raw, ok := meta[key]; ok {
		if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
			return fmt.Errorf("meta.%s is not an object keyed by agent (fix it before writing): %s", key, raw)
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	entries[id] = b
	meta[key], err = json.Marshal(entries)
	return err
}

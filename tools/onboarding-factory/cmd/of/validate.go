package main

import (
	"encoding/json"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"

	"irrlicht/tools/onboarding-factory/internal/desktopresults"
	"irrlicht/tools/onboarding-factory/internal/matrix"
	"irrlicht/tools/onboarding-factory/internal/provider"
	"irrlicht/tools/onboarding-factory/internal/shard"
	"irrlicht/tools/onboarding-factory/internal/validate"
)

var (
	idRe   = regexp.MustCompile(`^\d+\.\d+$`)
	nameRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

// allowedScenarioKeys is the exact MECE field set for a catalog scenario. Any
// other key is a schema violation (the factory keeps the structure minimal).
var allowedScenarioKeys = map[string]bool{
	"id": true, "name": true, "description": true,
	"acceptance_criteria": true, "process": true,
}

// finding is one validation violation. path locates it; msg explains it.
type finding struct {
	Path string `json:"path"`
	Msg  string `json:"msg"`
}

const (
	// catalogRelPath is the repo-relative catalog path used in finding
	// messages (the actual read goes through shard.File).
	catalogRelPath = "replaydata/agents/scenarios.json"
	// metadataJSONSuffix is appended to a cell's relative path to name its
	// metadata.json file in finding messages.
	metadataJSONSuffix = "/metadata.json"
)

// runValidate checks the whole replaydata tree for schema + referential
// integrity: the catalog parses and every scenario is the minimal 5-field
// shape with a well-formed unique id/name; every agent cell parses, links to a
// real scenario, and (when recorded) carries an expected.jsonl; no orphan
// recording folders sit under scenarios/. Exit 1 + findings on any violation.
func runValidate(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("of validate")
	var (
		asJSON   = fs.Bool("json", false, "emit findings as JSON")
		repoRoot = fs.String("repo-root", ".", "repository root")
	)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	// Resolved here for the reason absRoot's own doc comment gives: a relative
	// "--repo-root .." otherwise reported a catalog in which nothing is
	// recorded -- exit 0, no warning. runValidate did not do it. `of verify`,
	// the three `of record` verbs and the `of scenario`/`of agent`/`of cell`
	// writers still don't; they are out of scope here.
	*repoRoot = absRoot(*repoRoot)

	var findings []finding
	add := func(path, msg string) { findings = append(findings, finding{Path: path, Msg: msg}) }

	names := validateCatalog(*repoRoot, add)
	validateRecordingProfiles(*repoRoot, add)
	validateCells(*repoRoot, names, add)
	validateDesktopResults(*repoRoot, add)
	validateMaturityModel(*repoRoot, names, add)
	validateProviders(*repoRoot, add)

	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Path != findings[j].Path {
			return findings[i].Path < findings[j].Path
		}
		return findings[i].Msg < findings[j].Msg
	})

	if *asJSON {
		out := map[string]any{"ok": len(findings) == 0, "findings": findings}
		if findings == nil {
			out["findings"] = []finding{}
		}
		_ = writeJSON(stdout, out)
	} else if len(findings) == 0 {
		fmt.Fprintln(stdout, "of validate: OK — catalog + cells + provider manifests are schema-valid and referentially consistent")
	} else {
		fmt.Fprintf(stderr, "of validate: %d violation(s):\n", len(findings))
		for _, f := range findings {
			fmt.Fprintf(stderr, "  %s: %s\n", f.Path, f.Msg)
		}
	}
	if len(findings) > 0 {
		return exitFail
	}
	return exitOK
}

// validateProviders runs the replaydata/providers/ gate against a tree that
// has one.
//
// Scoping is by EXISTENCE alone, and that is worth explaining because the
// obvious stronger predicate does not work here. `of validate` runs against
// small fixture trees, and validate_maturity_test.go's maturityRepo carries
// BOTH an adapters.json and the whole core-12 scenario set while having no
// provider catalog -- so neither of the two predicates validateMaturityModel
// uses ("the model file exists", "this is a full catalog") separates the
// production repository from a fixture. Measured rather than assumed: wiring
// this gate to "adapters.json exists" failed six tests in
// validate_maturity_test.go, one per fixture that writes that file.
//
// The hole that leaves -- deleting the whole tree scopes the gate out -- is
// closed twice over, by mechanisms better suited to it than a validator that
// must also run on fixtures. `.github/workflows/replaydata-deletion-guard.yml`
// fails a PR deleting anything under replaydata/providers/ (its arm and the
// matching fixture in tools/lib/replaydata-deletion-guard_test.sh were added
// by #2008), and TestTheShippedProviderCatalogExists fails outright if this
// repository stops carrying the tree.
//
// The predicate is "something is at that path", not "a directory is". A
// replaydata/providers that has been clobbered into a regular file is then
// handed to ValidateRepo, which reports it -- whereas a directory test would
// have scoped the gate out in silence, which is the one answer this must not
// give. runValidate resolves --repo-root at the flag boundary, so root is
// already absolute here.
func validateProviders(repoRoot string, add func(path, msg string)) {
	if _, err := os.Stat(provider.Root(repoRoot)); err != nil {
		return
	}
	for _, f := range provider.ValidateRepo(repoRoot) {
		add(f.Path, f.Message)
	}
}

func validateDesktopResults(repoRoot string, add func(path, msg string)) {
	for _, resultFinding := range desktopresults.ValidateRepo(repoRoot) {
		add(resultFinding.Path, resultFinding.Message)
	}
}

// validateRecordingProfiles scans every recording directory independently of
// catalog and metadata parsing. A malformed or orphan cell must not hide an
// invalid profile manifest from repository validation.
func validateRecordingProfiles(repoRoot string, add func(path, msg string)) {
	agentsRoot := filepath.Join(repoRoot, "replaydata", "agents")
	err := filepath.WalkDir(agentsRoot, func(path string, entry iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			rel, _ := filepath.Rel(repoRoot, path)
			add(filepath.ToSlash(rel), "cannot scan recordings: "+walkErr.Error())
			return nil
		}
		if !entry.IsDir() || filepath.Base(filepath.Dir(path)) != "recordings" {
			return nil
		}
		rel, _ := filepath.Rel(repoRoot, path)
		_, err := matrix.LoadRecordingManifest(filepath.Join(path, "manifest.json"))
		if err != nil && !os.IsNotExist(err) {
			add(filepath.ToSlash(rel), "invalid manifest.json: "+err.Error())
		}
		return filepath.SkipDir
	})
	if err != nil {
		rel, _ := filepath.Rel(repoRoot, agentsRoot)
		add(filepath.ToSlash(rel), "cannot scan recordings: "+err.Error())
	}
}

// validateCatalog parses replaydata/agents/scenarios.json, enforces the 5-field
// scenario schema + id/name well-formedness + uniqueness, and returns the set
// of valid scenario names for the referential checks.
func validateCatalog(repoRoot string, add func(path, msg string)) map[string]bool {
	names := map[string]bool{}
	path := shard.File(repoRoot)
	b, err := os.ReadFile(path)
	if err != nil {
		add(catalogRelPath, fmt.Sprintf("cannot read catalog: %v", err))
		return names
	}
	var doc struct {
		Meta      json.RawMessage   `json:"meta"`
		Scenarios []json.RawMessage `json:"scenarios"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		add(catalogRelPath, fmt.Sprintf("catalog is not valid JSON: %v", err))
		return names
	}
	validateCatalogMeta(doc.Meta, add)
	if len(doc.Scenarios) == 0 {
		add(catalogRelPath, "catalog has no scenarios")
	}
	seenID := map[string]bool{}
	for _, raw := range doc.Scenarios {
		validateScenarioEntry(raw, seenID, names, add)
	}
	return names
}

// validateScenarioEntry validates one catalog scenario entry: its field set
// against allowedScenarioKeys, and its id/name well-formedness + uniqueness,
// recording into seenID/names as it goes (mirroring validateCatalog's
// original inline bookkeeping across the whole catalog).
func validateScenarioEntry(raw json.RawMessage, seenID map[string]bool, names map[string]bool, add func(path, msg string)) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		add(catalogRelPath, "a scenario entry is not a JSON object")
		return
	}
	var s struct{ ID, Name string }
	_ = json.Unmarshal(raw, &s)
	loc := "scenario " + s.Name
	if s.Name == "" {
		loc = "scenario id=" + s.ID
	}
	for k := range fields {
		if !allowedScenarioKeys[k] {
			add(loc, fmt.Sprintf("unexpected field %q (allowed: id, name, description, acceptance_criteria, process)", k))
		}
	}
	if s.ID == "" {
		add(loc, "missing id")
	} else if !idRe.MatchString(s.ID) {
		add(loc, fmt.Sprintf("id %q is not <section>.<index>", s.ID))
	} else if seenID[s.ID] {
		add(loc, fmt.Sprintf("duplicate id %q", s.ID))
	}
	seenID[s.ID] = true
	if s.Name == "" {
		add(loc, "missing name")
	} else {
		if !nameRe.MatchString(s.Name) {
			add(loc, fmt.Sprintf("name %q is not a kebab slug", s.Name))
		}
		if names[s.Name] {
			add(loc, fmt.Sprintf("duplicate name %q", s.Name))
		}
		names[s.Name] = true
	}
}

// validateCells checks each agent's scenarios/ cells: metadata.json parses,
// links to a real scenario (scenario_id FK), and recorded cells carry an
// expected.jsonl. Orphan folders (recordings but no metadata.json) are flagged.
func validateCells(repoRoot string, names map[string]bool, add func(path, msg string)) {
	for _, agent := range shard.Agents(repoRoot) {
		scenDir := filepath.Join(repoRoot, "replaydata", "agents", agent, "scenarios")
		entries, err := os.ReadDir(scenDir)
		if err != nil {
			continue // adapter may have no scenarios/ tree yet
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			validateCell(cellLoc{ScenDir: scenDir, Agent: agent, Folder: e.Name()}, names, add)
		}
	}
}

// cellLoc bundles the path-shaped fields identifying one agent's scenario
// cell folder — validateCell/validateCellFK/validateCellRecording used to
// thread scenDir/agent/folder/cellDir/rel individually (go:S107 excess args
// plus a CodeScene "string heavy function arguments" flag); rel()/dir() give
// the two derived paths every caller actually wants, computed once per call
// from the three fields that identify the folder.
type cellLoc struct {
	ScenDir string
	Agent   string
	Folder  string
}

// rel is the finding-message path: replaydata/agents/<agent>/scenarios/<folder>.
func (l cellLoc) rel() string {
	return filepath.Join("replaydata/agents", l.Agent, "scenarios", l.Folder)
}

// dir is the on-disk cell folder: <scenDir>/<folder>.
func (l cellLoc) dir() string {
	return filepath.Join(l.ScenDir, l.Folder)
}

// validateCell checks one agent's scenario cell folder: metadata.json parses,
// links to a real scenario (scenario_id FK), carries a well-formed recipe, and
// (when recorded) is a complete recording. Orphan folders (recordings but no
// metadata.json) are flagged.
func validateCell(loc cellLoc, names map[string]bool, add func(path, msg string)) {
	rel := loc.rel()
	cellDir := loc.dir()
	metaPath := filepath.Join(cellDir, "metadata.json")

	mb, err := os.ReadFile(metaPath)
	if err != nil {
		if dirHasChildren(filepath.Join(cellDir, "recordings")) {
			add(rel, "orphan recording folder: has recordings/ but no metadata.json")
		}
		return
	}
	var cell shard.ShardAgent
	if err := json.Unmarshal(mb, &cell); err != nil {
		add(rel+metadataJSONSuffix, fmt.Sprintf("not valid JSON: %v", err))
		return
	}
	validateCellFK(cell.ScenarioID, loc, names, add)
	// A recipe the driver will run must carry the fields the driver reads
	// positionally — a missing timeout_seconds once crashed a driver.
	if msg := recipeTimeoutFinding(cell.Details.Recipe); msg != "" {
		add(rel+metadataJSONSuffix, msg)
	}
	validateCellVocabulary(cell, rel, add)
	validateCellHold(mb, rel, add)
	// recorded uses the same disk signal validateCellRecording checks
	// completeness against (validate.RecordingDirs): "at least one
	// recordings/<name> dir exists". validateCellRecording below calls
	// validate.RecordingDirs(cellDir) again on its own — this is a second,
	// independent disk read, not a shared/cached value — but both calls read
	// the same deterministic directory listing, so they cannot disagree about
	// whether the cell is recorded.
	recorded := len(validate.RecordingDirs(cellDir)) > 0
	validateCellDriverConsistency(cell, rel, recorded, add)
	validateCellRecording(loc, add)
}

// validateCellDriverConsistency is the #1968 gate: a cell that is recorded
// must not carry a gap:<primitive> driver pillar on either tier, and — since
// the QA finding on the first cut of this check — a RECORDED cell may not
// leave its driver pillar unreadable (absent key or explicit JSON null)
// either. See matrix.ValidateDriverRecordedConsistency for the full
// argument, the daemon_capability exemption it deliberately does NOT apply
// here, and how it distinguishes "missing" from "present".
//
// Like validateCellVocabulary, it checks both tiers a cell stores
// (write.go's mirrorAssessmentPillars keeps them in sync, so checking only
// one would let the other half drift silently) — but the two tiers are NOT
// symmetric here. details.assessment.driver_capability is decoded through a
// *string (json.RawMessage → a narrow struct), which preserves the
// "absent/null vs present" distinction ValidateDriverRecordedConsistency
// needs. metadata.driver_capability cannot offer that distinction: by the
// time this function runs, shard.ShardAgent has already decoded the
// "metadata" block into a plain shard.ShardMetadata struct whose
// DriverCapability field is a bare string — an absent key, an explicit
// null, and a genuinely empty string all collapsed to "" before this
// function ever saw the value, and there is no raw bytes left here to
// re-read. That loss is harmless for THIS tier specifically: metadata is the
// overview mirror write.go's mirrorAssessmentPillars populates FROM
// details.assessment, so an empty overview is the ordinary shape for a cell
// nobody has round-tripped through the sanctioned writer yet, not evidence
// of a missing verdict the way an empty details.assessment is.
//
// A details.assessment blob that cannot even be decoded (a wrong-typed
// sibling field) is reported as its own finding rather than skipped —
// AGENTS.md's rule for a validator that cannot read its input: check MORE,
// never less, so an unreadable tier fails loudly instead of reading as "no
// violation".
func validateCellDriverConsistency(cell shard.ShardAgent, rel string, recorded bool, add func(path, msg string)) {
	path := rel + metadataJSONSuffix
	for _, msg := range matrix.ValidateDriverRecordedConsistency("metadata", &cell.Metadata.DriverCapability, recorded) {
		add(path, msg)
	}
	if len(cell.Details.Assessment) == 0 {
		return
	}
	var a struct {
		DriverCapability *string `json:"driver_capability"`
	}
	if err := json.Unmarshal(cell.Details.Assessment, &a); err != nil {
		add(path, fmt.Sprintf(
			"details.assessment is not a well-formed assessment object, so the #1968 driver/recorded "+
				"consistency check cannot read its driver_capability: %v", err))
		return
	}
	for _, msg := range matrix.ValidateDriverRecordedConsistency("details.assessment", a.DriverCapability, recorded) {
		add(path, msg)
	}
}

// validateCellVocabulary enforces the assessment-axis vocabulary defined in
// matrix/vocabulary.go against BOTH tiers a cell stores: the `metadata`
// overview block and the `details.assessment` detail block. write.go mirrors
// one into the other, so checking a single tier would let half a cell drift.
//
// This is what makes #1367's canonical spelling real rather than cosmetic:
// `of validate` is already a CI gate over the whole catalog, so a retired
// spelling cannot reach disk. The rules themselves live in the schema package
// (matrix.ValidateAxes); this function only supplies the two tiers.
func validateCellVocabulary(cell shard.ShardAgent, rel string, add func(path, msg string)) {
	path := rel + metadataJSONSuffix
	checkTier := func(tier, supports, daemon, driver string) {
		for _, msg := range matrix.ValidateAxes(tier, supports, daemon, driver) {
			add(path, msg)
		}
	}
	checkTier("metadata", cell.Metadata.AgentSupports,
		cell.Metadata.DaemonCapability, cell.Metadata.DriverCapability)

	if len(cell.Details.Assessment) == 0 {
		return
	}
	// Only the three axes are decoded, deliberately: details.assessment
	// averages ~8KB per cell (it carries the free-text assessment prose), and
	// decoding into matrix.AssessmentReport would materialise ~4MB of Body
	// strings across the catalog to read three short fields. Adding a fourth
	// axis means adding a check here either way, so the narrow struct costs no
	// drift safety.
	var a struct {
		AgentSupports    string `json:"agent_supports"`
		DaemonCapability string `json:"daemon_capability"`
		DriverCapability string `json:"driver_capability"`
	}
	// The decode error is deliberately NOT used to skip this tier. Go's decoder
	// populates every field that DID decode and still returns an error when any
	// sibling is wrong-typed — so gating on `err == nil` would let a single
	// unrelated type slip switch off the retired-spelling check for all three
	// axes, and the cell would validate clean. That inverts the rule AGENTS.md
	// states for skill-lint: when input cannot be parsed with confidence,
	// degrade toward MORE checking, never less.
	if err := json.Unmarshal(cell.Details.Assessment, &a); err != nil {
		add(path, fmt.Sprintf("details.assessment is not a well-formed assessment object: %v", err))
	}
	checkTier("details.assessment", a.AgentSupports, a.DaemonCapability, a.DriverCapability)
}

// validateCellHold checks a cell's hold record (#2227) against its schema:
// shard.ParseCellHold over the file's own bytes, the same check `of cell
// write` runs before it writes one. It reads the bytes rather than the
// decoded cell because the decode matches the "hold" key in any case.
func validateCellHold(metadata []byte, rel string, add func(path, msg string)) {
	_, violations := shard.ParseCellHold(metadata)
	for _, msg := range violations {
		add(rel+metadataJSONSuffix, msg)
	}
}

// validateCellFK checks that scenarioID is set and resolves to a catalog
// scenario — the cell→catalog foreign key.
func validateCellFK(scenarioID string, loc cellLoc, names map[string]bool, add func(path, msg string)) {
	rel := loc.rel()
	if scenarioID == "" {
		add(rel+metadataJSONSuffix, "missing scenario_id (the cell→catalog foreign key)")
	} else if !names[scenarioID] {
		add(rel+metadataJSONSuffix, fmt.Sprintf("scenario_id %q not in the catalog", scenarioID))
	}
}

// validateCellRecording checks the newest recording within each profile for
// completeness. Repository-wide profile validation is independent of cell
// metadata and lives in validateRecordingProfiles.
func validateCellRecording(loc cellLoc, add func(path, msg string)) {
	cellDir := loc.dir()
	rel := loc.rel()
	recDirs := validate.RecordingDirs(cellDir)
	if len(recDirs) == 0 {
		return
	}
	if !fileExists(filepath.Join(cellDir, "expected.jsonl")) {
		add(rel, "recorded cell is missing expected.jsonl")
	}

	for _, recDir := range recordingCompletenessTargets(recDirs) {
		recRel := filepath.Join(rel, "recordings", filepath.Base(recDir))
		addRecordingCompleteness(recDir, recRel, add)
	}
}

// recordingCompletenessTargets returns the newest recording per valid profile
// plus malformed recordings that still require structural checks.
func recordingCompletenessTargets(recDirs []string) []string {
	newest, malformed := indexCompletenessRecordings(recDirs)
	targets := append([]string(nil), malformed...)
	for _, profile := range matrix.ExecutionProfiles() {
		if recDir := newest[profile]; recDir != "" {
			targets = append(targets, recDir)
		}
	}
	return targets
}

func indexCompletenessRecordings(recDirs []string) (map[matrix.ExecutionProfile]string, []string) {
	newest := make(map[matrix.ExecutionProfile]string, len(matrix.ExecutionProfiles()))
	var malformed []string
	for _, recDir := range recDirs {
		manifest, err := matrix.LoadRecordingManifestOrLegacy(filepath.Join(recDir, "manifest.json"))
		if err != nil {
			malformed = append(malformed, recDir)
			continue
		}
		if newest[manifest.ExecutionProfile] == "" {
			newest[manifest.ExecutionProfile] = recDir
		}
	}
	return newest, malformed
}

func addRecordingCompleteness(recDir, recRel string, add func(path, msg string)) {
	for _, message := range validate.RecordingComplete(recDir) {
		add(recRel, "incomplete recording: "+message)
	}
}

func dirHasChildren(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

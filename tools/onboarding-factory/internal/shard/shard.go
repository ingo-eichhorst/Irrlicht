// Package shard is the onboarding-matrix data model. The scenario catalog is a
// single file replaydata/agents/scenarios.json = {"meta": {...}, "scenarios": [...]};
// each (scenario, adapter) cell is a metadata.json at
// replaydata/agents/<adapter>/scenarios/<id>_<name>/metadata.json (folders are
// prefixed by the scenario's dashed id). It lives in its own package (rather
// than under internal/viewer) so BOTH the viewer AND the matrix model can
// import it — viewer imports matrix, so the shared types sit in a third package
// both depend on.
package shard

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// metadataFileName is the on-disk filename for one (scenario, adapter)
// cell's metadata, e.g.
// replaydata/agents/<adapter>/scenarios/<folder>/metadata.json.
const metadataFileName = "metadata.json"

// Shard is one scenario's unified object: the agent-AGNOSTIC spec for one
// matrix row. It lives in the catalog replaydata/agents/scenarios.json. A
// scenario is just identity (id, name) + three markdown-ish fields: a one-line
// description, the agent-neutral process to exercise it, and the acceptance
// criteria. Nothing agent-specific lives here — per-(scenario,adapter) cell data
// (assessment, recipe, artifacts, verdict) lives in
// replaydata/agents/<adapter>/scenarios/<folder>/metadata.json.
//
// Recording artifacts stay on disk under
// replaydata/agents/<adapter>/{scenarios,regressions}/<name>/.
type Shard struct {
	ID                 string `json:"id"`   // stable section.index, e.g. "2.19"
	Name               string `json:"name"` // row identity / coverage_id (kebab slug)
	Description        string `json:"description,omitempty"`
	AcceptanceCriteria string `json:"acceptance_criteria,omitempty"` // markdown
	Process            string `json:"process,omitempty"`             // markdown
}

// ShardAgent is one (scenario, adapter) cell. It lives at
// replaydata/agents/<adapter>/scenarios/<folder>/metadata.json. ScenarioID
// ties variant-folder cells (where folder ≠ scenario name) back to their
// parent scenario shard.
//
// Recording artifacts are NOT stored here. The on-disk recordings/<name>/ tree
// is the single source of truth: whether a cell is recorded, which recording is
// newest, and where each file lives are all resolved from disk
// (validate.NewestRecordingDir / RecordingComplete). metadata.json carries only
// the assessment overview + detail tiers, which are not derivable from disk.
type ShardAgent struct {
	ScenarioID string        `json:"scenario_id,omitempty"` // coverage_id; set when folder ≠ scenario name
	Metadata   ShardMetadata `json:"metadata,omitempty"`
	Details    ShardDetails  `json:"details,omitempty"`
	// Hold is the cell's optional hold record (#2227), kept raw so the writer
	// round-trips exactly what was written and ParseHold sees every key.
	Hold json.RawMessage `json:"hold,omitempty"`

	// Folder is the cell's on-disk folder name (e.g. "5-4_architect-editor-pair").
	// Populated by the loaders from the directory they read; never serialized
	// (json:"-"), so it can't leak back into metadata.json. Lets callers resolve
	// the cell dir for disk lookups without a second scenario_id scan.
	Folder string `json:"-"`
}

// ShardMetadata is the overview tier — what the matrix needs to render a
// cell's status without opening the detail view.
type ShardMetadata struct {
	AgentSupports    string  `json:"agent_supports,omitempty"`
	DaemonCapability string  `json:"daemon_capability,omitempty"`
	DriverCapability string  `json:"driver_capability,omitempty"`
	PassRate         string  `json:"pass_rate,omitempty"`
	AgentCLIVersion  string  `json:"agent_cli_version,omitempty"`
	DaemonVersion    string  `json:"daemon_version,omitempty"`
	Confidence       float64 `json:"confidence,omitempty"`
	Notes            string  `json:"notes,omitempty"`
}

// ShardDetails is the detail tier — loaded when a cell is opened. Expected /
// ExpectedMeta are reserved for a possible future fold-in of expected.jsonl;
// for now expected.jsonl stays on disk and these stay empty. Recipe is the
// old by_adapter block.
type ShardDetails struct {
	Assessment   json.RawMessage   `json:"assessment,omitempty"`
	Expected     []json.RawMessage `json:"expected,omitempty"`
	ExpectedMeta json.RawMessage   `json:"expected_meta,omitempty"`
	Recipe       json.RawMessage   `json:"recipe,omitempty"`
}

// Meta is the global replaydata/agents/scenarios.json meta block: the
// onboarded-adapter column set (min_versions) plus each adapter's transcript
// file extension. (The former capability_vocab was pruned in #529 — it backed
// the dropped scenario `requires` gate and the deleted discover-agent.sh, and
// nothing reads it under the factory model.)
type Meta struct {
	MinVersions          map[string]string `json:"min_versions"`
	TranscriptExtensions map[string]string `json:"transcript_extensions"`
}

// sanitizePathComponent returns name reduced to a single, safe path segment:
// "" if name is empty, ".", "..", or contains a path separator after taking
// its final element — filepath.Base alone isn't enough here since
// filepath.Base("..") returns ".." unchanged (".." IS its own last element),
// which would otherwise let AgentCellDir's callers escape the agents/<adapter>/
// sandbox by one level. A caller that gets "" back will simply fail to find
// anything on disk, which is the safe outcome for a rejected input.
func sanitizePathComponent(name string) string {
	name = filepath.Base(name)
	if name == "." || name == ".." {
		return ""
	}
	return name
}

// AgentCellDir returns the directory that holds one (adapter, scenario) cell:
// replaydata/agents/<adapter>/scenarios/<folder>. Folder is the on-disk
// recording folder — the dashed-id-prefixed scenario name for standard cells
// (e.g. 5-4_architect-editor-pair), or a prefixed variant name otherwise.
//
// adapter and folder are reduced to a single safe path segment before
// joining — a defense-in-depth backstop (this package has no HTTP layer of
// its own to enforce it) against a caller passing a path-separator- or
// "../"-containing value through to the filesystem. The viewer's HTTP
// handler already restricts these to a `^[a-z0-9][a-z0-9_-]*$` slug before
// they ever reach here, so this is a no-op for every legitimate caller.
// SlugForAdapter maps a daemon adapter's agent.Identity.Name to the directory
// name it uses under replaydata/agents. Only claude-code differs — the
// pre-#319 spelling survives in the registry — while gemini-cli, kiro-cli and
// mistral-vibe match their slugs verbatim, hyphens and all.
//
// This package owns "where does adapter X live on disk" (AgentCellDir,
// AgentFolderForScenario), so the mapping belongs here rather than being
// re-derived by each caller that indexes the catalog by registry name.
func SlugForAdapter(identityName string) string {
	if identityName == "claude-code" {
		return "claudecode"
	}
	return identityName
}

// columnAdapters names every column (a replaydata/agents/<slug> directory)
// whose daemon adapter's agent.Identity.Name differs from the slug. Every
// other column's slug IS its adapter's name.
//
// The map is many-to-one by design (#2109): the opencode-v2 column records
// OpenCode 2.x and replays through the same opencode adapter as the opencode
// column, so opencode has two columns and SlugForAdapter — one answer per
// adapter — cannot invert it. The mistral-vibe-v3 column (#2190) is the same
// shape: Vibe 3.x, replayed through the mistral-vibe adapter.
//
// The shell rig carries a mirror of this map
// (scripts/lib/adapter-slug.sh adapter_slug_to_daemon_name), because a
// recording daemon told IRRLICHT_RECORD_ADAPTERS=<slug> scopes the recorded
// adapter's own hooks OUT on an exact-string miss.
// TestShellSlugMapMatchesTheGoMap keeps the two equal.
var columnAdapters = map[string]string{
	"claudecode":       "claude-code",
	"deepseek-harness": "dsh",
	"mistral-vibe-v3":  "mistral-vibe",
	"opencode-v2":      "opencode",
}

// DaemonAdapterForSlug maps a column slug to the agent.Identity.Name of the
// daemon adapter that records and replays it. A slug outside columnAdapters
// is returned unchanged, so a caller that must refuse an unknown name checks
// the result against the adapter registry itself.
func DaemonAdapterForSlug(slug string) string {
	if a, ok := columnAdapters[slug]; ok {
		return a
	}
	return slug
}

// ColumnsFor returns, in the given order, the columns among columns (normally
// Agents) that DaemonAdapterForSlug routes to adapter — opencode's are
// opencode and opencode-v2, dsh's is deepseek-harness. Empty when the catalog
// has no column for it; each caller decides what that means.
func ColumnsFor(columns []string, adapter string) []string {
	var out []string
	for _, col := range columns {
		if DaemonAdapterForSlug(col) == adapter {
			out = append(out, col)
		}
	}
	return out
}

// AliasedColumns returns the sorted slugs of every column whose directory is
// not its adapter's name — the keys of the map DaemonAdapterForSlug reads.
func AliasedColumns() []string {
	out := make([]string, 0, len(columnAdapters))
	for slug := range columnAdapters {
		out = append(out, slug)
	}
	sort.Strings(out)
	return out
}

func AgentCellDir(repoRoot, adapter, folder string) string {
	return filepath.Join(repoRoot, "replaydata", "agents", sanitizePathComponent(adapter), "scenarios", sanitizePathComponent(folder))
}

// LoadAgentCell reads replaydata/agents/<adapter>/scenarios/<folder>/metadata.json
// by its on-disk folder name. ok is false when the file is absent or malformed.
// Use this when you already know the folder (e.g. the viewer detail endpoint,
// keyed by the on-disk folder).
func LoadAgentCell(repoRoot, adapter, folder string) (*ShardAgent, bool) {
	b, err := os.ReadFile(filepath.Join(AgentCellDir(repoRoot, adapter, folder), metadataFileName))
	if err != nil {
		return nil, false
	}
	var cell ShardAgent
	if json.Unmarshal(b, &cell) != nil {
		return nil, false
	}
	cell.Folder = folder
	return &cell, true
}

// LoadAdapterCells scans one adapter's scenarios/ tree once and returns its
// cells keyed by ScenarioID (coverage_id). Every metadata.json carries a
// scenario_id, so folder names (now id-prefixed) don't need to be guessed.
// Empty map on any error; never returns an error. A metadata.json that cannot
// be read or decoded is skipped: ReadAdapterCells reports it.
func LoadAdapterCells(repoRoot, adapter string) map[string]*ShardAgent {
	cells, _ := ReadAdapterCells(repoRoot, adapter)
	return cells.Cells
}

// AdapterCells is one adapter's cells as LoadAdapterCells returns them, with
// what that loader leaves out: each cell's metadata.json bytes, and the
// folders whose metadata.json exists but cannot be read or decoded.
type AdapterCells struct {
	Cells map[string]*ShardAgent
	// Raw holds each cell's metadata.json as read, keyed like Cells.
	Raw        map[string][]byte
	Unreadable []UnreadableCell // in folder order
}

// UnreadableCell is a cell folder whose metadata.json exists but cannot be
// read or decoded as a ShardAgent.
type UnreadableCell struct {
	Folder string
	// ScenarioID is the file's scenario_id when the file is JSON whose
	// scenario_id still decodes, as when another field has the wrong type.
	ScenarioID string
	// ReadOK is true when the file was read and Err is the error decoding
	// it, false when Err is the error reading it.
	ReadOK bool
	Err    error
}

// ReadAdapterCells is LoadAdapterCells for a caller that must not lose a cell
// in silence (`of ledger`, #2227). It returns the error that stops it from
// listing the adapter's scenarios/ directory, a missing one included.
func ReadAdapterCells(repoRoot, adapter string) (AdapterCells, error) {
	out := AdapterCells{Cells: map[string]*ShardAgent{}, Raw: map[string][]byte{}}
	scenDir := filepath.Join(repoRoot, "replaydata", "agents", sanitizePathComponent(adapter), "scenarios")
	entries, err := os.ReadDir(scenDir)
	if err != nil {
		return out, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(scenDir, e.Name(), metadataFileName))
		if errors.Is(err, fs.ErrNotExist) {
			continue // no metadata.json, no cell; `of validate` flags one with recordings
		}
		if err != nil {
			out.Unreadable = append(out.Unreadable, UnreadableCell{Folder: e.Name(), Err: err})
			continue
		}
		var cell ShardAgent
		if err := json.Unmarshal(b, &cell); err != nil {
			bad := UnreadableCell{Folder: e.Name(), ReadOK: true, Err: err}
			var id struct {
				ScenarioID string `json:"scenario_id"`
			}
			if json.Unmarshal(b, &id) == nil {
				bad.ScenarioID = id.ScenarioID
			}
			out.Unreadable = append(out.Unreadable, bad)
			continue
		}
		cell.Folder = e.Name()
		key := cell.ScenarioID
		if key == "" {
			key = e.Name() // defensive: a cell without scenario_id keys on its folder
		}
		out.Cells[key] = &cell
		out.Raw[key] = b
	}
	return out, nil
}

// LoadAllCells loads every onboarded adapter's cell for the given scenario
// (coverage_id), keyed by adapter. Convenience wrapper over LoadAdapterCells.
func LoadAllCells(repoRoot, scenarioName string) map[string]*ShardAgent {
	out := map[string]*ShardAgent{}
	for _, adapter := range Agents(repoRoot) {
		if cell, ok := LoadAdapterCells(repoRoot, adapter)[scenarioName]; ok {
			out[adapter] = cell
		}
	}
	return out
}

// File is the path to the consolidated scenario catalog.
func File(repoRoot string) string {
	return filepath.Join(repoRoot, "replaydata", "agents", "scenarios.json")
}

// catalog is the on-disk shape of replaydata/agents/scenarios.json.
type catalog struct {
	Meta      Meta    `json:"meta"`
	Scenarios []Shard `json:"scenarios"`
}

// loadCatalog reads + parses replaydata/agents/scenarios.json. ok is false on any
// error (missing file, malformed JSON).
func loadCatalog(repoRoot string) (catalog, bool) {
	var c catalog
	b, err := os.ReadFile(File(repoRoot))
	if err != nil {
		return c, false
	}
	if json.Unmarshal(b, &c) != nil {
		return c, false
	}
	return c, true
}

// LoadAll reads every scenario from replaydata/agents/scenarios.json, sorted by stable
// id (section, then index). Returns nil on any error.
func LoadAll(repoRoot string) []Shard {
	c, ok := loadCatalog(repoRoot)
	if !ok {
		return nil
	}
	out := c.Scenarios
	sort.SliceStable(out, func(i, j int) bool { return lessShardID(out[i].ID, out[j].ID) })
	return out
}

// Load reads a single scenario by name. Returns ok=false when absent.
func Load(repoRoot, name string) (Shard, bool) {
	c, ok := loadCatalog(repoRoot)
	if !ok {
		return Shard{}, false
	}
	for _, s := range c.Scenarios {
		if s.Name == name {
			return s, true
		}
	}
	return Shard{}, false
}

// FolderForScenario returns the on-disk recording folder for a standard cell:
// the scenario's dashed id, an underscore, then the scenario name
// (e.g. "5-4_architect-editor-pair"). Empty when the scenario is unknown.
// Variant-folder cells don't follow this rule — resolve a specific adapter's
// cell with AgentFolderForScenario instead.
func FolderForScenario(repoRoot, name string) string {
	s, ok := Load(repoRoot, name)
	if !ok {
		return ""
	}
	return strings.ReplaceAll(s.ID, ".", "-") + "_" + name
}

// AgentFolderForScenario resolves the on-disk folder for one (adapter, scenario)
// cell. It prefers an EXISTING folder whose metadata.json carries the matching
// scenario_id — so a variant-folder cell (e.g. codex's "2-20_interrupted-turn"
// for scenario "user-esc-interrupt", or pi's "2-17_agent-question-pending" for
// "user-blocking-question") resolves to where its recordings actually live —
// and falls back to the canonical <dashed-id>_<name> when no cell exists yet
// (a brand-new cell). Empty only when the scenario is unknown and no folder is
// on disk. This is the bash rig's `shard_folder` (scan-by-scenario_id) in Go;
// of cell write/spec and of verify all go through it so a cell's metadata.json,
// expected.jsonl, and recordings never split across two folders.
func AgentFolderForScenario(repoRoot, adapter, name string) string {
	scenDir := filepath.Join(repoRoot, "replaydata", "agents", sanitizePathComponent(adapter), "scenarios")
	if entries, err := os.ReadDir(scenDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			b, err := os.ReadFile(filepath.Join(scenDir, e.Name(), metadataFileName))
			if err != nil {
				continue
			}
			var cell ShardAgent
			if json.Unmarshal(b, &cell) == nil && cell.ScenarioID == name {
				return e.Name()
			}
		}
	}
	return FolderForScenario(repoRoot, name) // canonical fallback (new cell)
}

// LoadMeta reads the `meta` block of replaydata/agents/scenarios.json. Returns an
// empty Meta on any error — callers tolerate an empty column set.
func LoadMeta(repoRoot string) Meta {
	c, ok := loadCatalog(repoRoot)
	if !ok {
		return Meta{}
	}
	return c.Meta
}

// Agents returns the SORTED keys of LoadMeta().MinVersions — the onboarded
// adapter column set. Empty when _meta.json is absent or malformed.
func Agents(repoRoot string) []string {
	mv := LoadMeta(repoRoot).MinVersions
	out := make([]string, 0, len(mv))
	for a := range mv {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

// lessShardID orders "section.index" ids numerically (so "2.10" sorts after
// "2.9", not before it). Falls back to lexical order when either id isn't a
// well-formed "<int>.<int>".
func lessShardID(a, b string) bool {
	as, ai, aok := SplitID(a)
	bs, bi, bok := SplitID(b)
	if !aok || !bok {
		return a < b
	}
	if as != bs {
		return as < bs
	}
	return ai < bi
}

// SplitID parses a "<section>.<index>" id. ok is false when the shape doesn't
// match (no dot, or non-numeric parts). Exported so the matrix model reuses
// this one parser instead of duplicating it (#511).
func SplitID(id string) (section, index int, ok bool) {
	parts := strings.SplitN(id, ".", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	var err1, err2 error
	section, err1 = strconv.Atoi(parts[0])
	index, err2 = strconv.Atoi(parts[1])
	return section, index, err1 == nil && err2 == nil
}

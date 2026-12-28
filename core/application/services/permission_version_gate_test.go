package services

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	// Importing an adapter from the services package is confined to this test
	// file and is the point of the composition test below: it is the only place
	// the real declaration and the real enforcement meet. Test-only, so it does
	// not affect the hexagonal import direction core/architecture_test.go
	// enforces (that walks non-test package imports).
	"irrlicht/core/adapters/inbound/agents/codex"
	"irrlicht/core/adapters/inbound/agents/copilot"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// This file covers the RUNTIME half of the issue #1365 obligation: that
// PermissionService actually consults a declared version floor before running
// an Apply closure. The static half — that each adapter declares a sane floor
// covering every event it installs — is contracttesting.AssertHookVersionGate,
// wired from the adapter packages. The split is the one AssertPermissionGated
// draws, and it exists because a declaration nobody reads is indistinguishable
// from no declaration at all.

// gateLog captures what the service reported. The log line is not incidental
// here: the same string is recorded as the permission's EffectError, which is
// what #1362's consent-effect surfacing renders in both wizards.
type gateLog struct {
	mu     sync.Mutex
	infos  []string
	errors []string
}

func (l *gateLog) LogInfo(_, _, msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.infos = append(l.infos, msg)
}

func (l *gateLog) LogError(_, _, msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors = append(l.errors, msg)
}

func (l *gateLog) LogProcessingTime(_, _ string, _ int64, _ int, _ string) {}
func (l *gateLog) Close() error                                            { return nil }

func (l *gateLog) errorMentioning(needles ...string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.errors {
		all := true
		for _, n := range needles {
			if !strings.Contains(e, n) {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

// gatedHooksPermission builds a hooks permission whose Apply records whether it
// ran, so a test can tell "refused" from "installed" the way the filesystem
// would. floor is the declared minimum; observed is what the machine reports.
func gatedHooksPermission(floor, observed string, applied *bool) agent.Permission {
	return agent.Permission{
		Key:    "hooks",
		Kind:   permission.KindModify,
		Title:  "Install status hooks",
		Apply:  func() error { *applied = true; return nil },
		Remove: func() error { *applied = false; return nil },
		Writes: &agent.ManagedUserFile{
			Path:      func() (string, error) { return "/tmp/irrlicht-1365-test.json", nil },
			Uninstall: func() (bool, error) { return false, nil },
			Version: &agent.VersionGate{
				Min:      floor,
				Observed: func() string { return observed },
			},
		},
	}
}

func newGateService() (*PermissionService, *gateLog) {
	log := &gateLog{}
	// newPermissionService rather than a struct literal: it owns every map
	// allocation, so this helper does not have to keep a hand-written list of
	// which ones the service happens to write to today (#1400).
	svc := newPermissionService()
	svc.log = log
	return svc, log
}

func grant(svc *PermissionService, p agent.Permission) {
	svc.runClosureEffect(pendingEffect{"test-agent", p, permission.StateGranted})
}

func TestHookVersionGate_RefusesBelowFloorAndSaysWhy(t *testing.T) {
	applied := false
	svc, log := newGateService()

	grant(svc, gatedHooksPermission("2.1.122", "2.1.121", &applied))

	if applied {
		t.Error("Apply ran although the installed CLI is below the declared floor — " +
			"refusing means nothing is written, not that a half-install is tidied up after")
	}
	if !log.errorMentioning("2.1.121", "2.1.122") {
		t.Errorf("no logged failure naming both the installed and the required version; "+
			"errors were %v — the refusal is the only thing the user ever sees", log.errors)
	}
}

// TestHookVersionGate_FloorRefusalRemovesNothing is a LOCK (#2105): it passed
// before the ceiling existed and pins that the floor stays write-free in BOTH
// directions. A floor refusal cannot tell a stale probe — cliprobe resolves
// /opt/homebrew/bin before PATH, so it can read a brew 1.x while the user runs
// something else (#2105 correction 1) — from a real downgrade, and making it
// delete would change behaviour for every hook adapter that declares a floor.
func TestHookVersionGate_FloorRefusalRemovesNothing(t *testing.T) {
	applied := false
	svc, _ := newGateService()
	p := gatedHooksPermission("2.1.122", "2.1.121", &applied)
	uninstalls := countUninstalls(p)

	grant(svc, p)

	if *uninstalls != 0 {
		t.Errorf("a FLOOR refusal called Writes.Uninstall %d time(s); only the ceiling removes "+
			"an earlier install", *uninstalls)
	}
}

// countUninstalls swaps p's Writes.Uninstall for one that counts its calls and
// reports a removal, returning the counter.
func countUninstalls(p agent.Permission) *int {
	n := 0
	p.Writes.Uninstall = func() (bool, error) { n++; return true, nil }
	return &n
}

// TestHookVersionGate_CeilingAloneIsEnforced pins that a gate is "declared"
// when it states either bound (#2105). Before the ceiling, hookVersionRefusal
// returned early on an empty Min, so a ceiling-only gate would have been
// skipped without a word. AssertHookVersionGate requires a floor of every hooks
// permission, so no adapter ships this shape; the service must not depend on
// that to enforce what is declared.
func TestHookVersionGate_CeilingAloneIsEnforced(t *testing.T) {
	applied := false
	svc, _ := newGateService()
	p := gatedHooksPermission("", "2.1.4", &applied)
	p.Writes.Version.Max = "2.0.0"

	grant(svc, p)

	if applied {
		t.Error("Apply ran at 2.1.4 against a gate whose only bound is a 2.0.0 ceiling")
	}
}

// TestHookVersionGate_CeilingRefusesAndRemovesTheStaleArtifact is #2105's
// red-first defect test for the service half. Before the ceiling existed a CLI
// at or above a declared Max was installed into like any other, and the file an
// earlier 1.x install left behind stayed for opencode 2.x to reject on every
// load. A ceiling refusal must (a) not run Apply, (b) say why with both
// versions, and (c) remove the earlier install through the adapter's own
// sentinel-checked Uninstall.
func TestHookVersionGate_CeilingRefusesAndRemovesTheStaleArtifact(t *testing.T) {
	applied := false
	svc, log := newGateService()
	p := gatedHooksPermission("1.14.50", "2.1.4", &applied)
	p.Writes.Version.Max = "2.0.0"
	uninstalls := countUninstalls(p)

	grant(svc, p)

	if applied {
		t.Error("Apply ran although the installed CLI is at or above the declared ceiling")
	}
	if !log.errorMentioning("2.1.4", "2.0.0") {
		t.Errorf("no logged failure naming both the installed version and the ceiling; "+
			"errors were %v", log.errors)
	}
	svc.mu.Lock()
	reason := svc.effectErrs[effectKey("test-agent", "hooks")]
	svc.mu.Unlock()
	if !strings.Contains(reason, "2.1.4") || !strings.Contains(reason, "2.0.0") {
		t.Errorf("EffectError = %q, want it to name 2.1.4 and the 2.0.0 ceiling — it is what "+
			"both wizards render as \"granted but NOT applied, because …\"", reason)
	}
	if *uninstalls != 1 {
		t.Errorf("Writes.Uninstall ran %d time(s), want 1: the file an earlier install left "+
			"behind is what opencode 2.x rejects on every load", *uninstalls)
	}
}

func TestHookVersionGate_InstallsAtOrAboveFloor(t *testing.T) {
	for _, v := range []string{"2.1.122", "2.1.226", "3.0.0"} {
		applied := false
		svc, _ := newGateService()

		grant(svc, gatedHooksPermission("2.1.122", v, &applied))

		if !applied {
			t.Errorf("Apply did not run at CLI version %s, at or above the floor", v)
		}
	}
}

// TestHookVersionGate_UnknownVersionInstalls is a LOCK on the fail-open
// direction, not a defect test. A daemon started by launchd routinely cannot
// see the user's CLI at all — minimal PATH, binary in ~/.local/bin — and
// refusing there would produce the exact "granted, but the channel never fires"
// outcome #1365 is about, reached from the other side.
func TestHookVersionGate_UnknownVersionInstalls(t *testing.T) {
	for _, unreadable := range []string{"", "garbage", "2.1"} {
		applied := false
		svc, _ := newGateService()
		p := gatedHooksPermission("2.1.122", unreadable, &applied)
		p.Writes.Version.Probe = nil // nothing left to learn the version from

		grant(svc, p)

		if !applied {
			t.Errorf("Apply was skipped on unreadable version %q — unknown is not old", unreadable)
		}
	}
}

// TestHookVersionGate_RevokeIsNeverGated pins that taking our entries back out
// works at any version. A user on an old CLI that somehow has entries installed
// must still be able to remove them; gating Remove would strand them.
func TestHookVersionGate_RevokeIsNeverGated(t *testing.T) {
	applied := true
	svc, _ := newGateService()
	p := gatedHooksPermission("2.1.122", "1.0.0", &applied)

	svc.runClosureEffect(pendingEffect{"test-agent", p, permission.StateDenied})

	if applied {
		t.Error("Remove was gated on the CLI version; uninstall must always be possible")
	}
}

// TestHookVersionGate_NoFloorDeclaredInstalls pins that the gate is opt-in, so
// every non-hook permission — and any hook adapter that has not declared a
// floor — behaves exactly as before.
func TestHookVersionGate_NoFloorDeclaredInstalls(t *testing.T) {
	applied := false
	svc, _ := newGateService()

	grant(svc, gatedHooksPermission("", "1.0.0", &applied))

	if !applied {
		t.Error("Apply was skipped for a permission declaring no floor")
	}

	applied = false
	svc2, _ := newGateService()
	svc2.runClosureEffect(pendingEffect{"test-agent", agent.Permission{
		Key:   "statusline",
		Kind:  permission.KindModify,
		Apply: func() error { applied = true; return nil },
	}, permission.StateGranted})

	if !applied {
		t.Error("Apply was skipped for a permission with no agent.ManagedUserFile at all")
	}
}

// TestHookVersionGate_ProbeFailureInstallsAndSaysSo pins both halves of the
// missing/hung/unparseable-probe case: the install proceeds (fail open), and
// the fact that the gate could not check is recorded rather than passing
// silently as "checked and approved".
func TestHookVersionGate_ProbeFailureInstallsAndSaysSo(t *testing.T) {
	applied := false
	svc, log := newGateService()
	p := gatedHooksPermission("2.1.122", "", &applied)
	p.Writes.Version.Probe = []string{"irrlicht-no-such-binary-1365"}

	grant(svc, p)

	if !applied {
		t.Error("Apply was skipped because the version probe could not run; a binary the " +
			"daemon cannot see is not an old binary")
	}
	if len(log.infos) == 0 {
		t.Error("a probe that could not run left no trace; an unchecked gate must not be " +
			"indistinguishable from a passed one")
	}
}

// TestHookVersionGate_ProbeFailureWithAKnownVersionSaysWhatFollows pins the
// log line #2340 caught contradicting itself 52µs apart: "version probe failed
// …; installing anyway" followed by "failed to apply … installed CLI is 0.0.0".
// When the probe cannot run, resolveInstalledVersion keeps the passive answer,
// and a passive answer that parses is graded — refused here. The line has to
// say that, not promise an install that does not happen.
//
// The refusal itself is a LOCK: it passed before this change and pins that the
// decision did not move, only what is said about it.
func TestHookVersionGate_ProbeFailureWithAKnownVersionSaysWhatFollows(t *testing.T) {
	applied := false
	svc, log := newGateService()
	p := gatedHooksPermission("2.1.122", "2.1.121", &applied)
	p.Writes.Version.Probe = []string{"irrlicht-no-such-binary-2340"}

	grant(svc, p)

	if applied {
		t.Fatal("Apply ran: a failed probe turned a known below-floor version into an install")
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	var probeLine string
	for _, m := range log.infos {
		if strings.Contains(m, "version probe failed") {
			probeLine = m
		}
	}
	if probeLine == "" {
		t.Fatalf("no probe-failure line was logged, so the wording below asserts nothing; infos: %v", log.infos)
	}
	if strings.Contains(probeLine, "installing anyway") {
		t.Errorf("probe-failure line promises an install the gate then refuses: %q", probeLine)
	}
	if !strings.Contains(probeLine, "2.1.121") {
		t.Errorf("probe-failure line does not name the version that is graded instead: %q", probeLine)
	}
}

// TestHookVersionGate_RealCopilotDeclarationInstallsOnPlaceholderVersion is the
// #2340 composition test: the real Copilot declaration and the real service,
// against a session-state tree whose newest transcript carries the 0.0.0 VS
// Code's embedded runtime stamps, with no Copilot CLI the probe could ask. It
// was refused as "installed CLI is 0.0.0, which is older than the 1.0.26"
// before the adapter read the placeholder as unknown.
func TestHookVersionGate_RealCopilotDeclarationInstallsOnPlaceholderVersion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	session := filepath.Join(home, "session-state", "s1")
	if err := os.MkdirAll(session, 0o755); err != nil {
		t.Fatalf("mkdir session: %v", err)
	}
	start := `{"type":"session.start","data":{"producer":"copilot-agent","copilotVersion":"0.0.0"}}` + "\n"
	if err := os.WriteFile(filepath.Join(session, "events.jsonl"), []byte(start), 0o600); err != nil {
		t.Fatalf("write session: %v", err)
	}

	var hooks agent.Permission
	for _, p := range copilot.Agent().Permissions {
		if p.Key == copilot.PermissionKeyHooks {
			hooks = p
			break
		}
	}
	if hooks.Key == "" || hooks.Writes == nil || hooks.Writes.Version == nil {
		t.Fatal("copilot declares no version-gated hooks permission")
	}
	if len(hooks.Writes.Version.Probe) == 0 {
		t.Fatal("copilot declares no probe; the line below would be hiding its absence")
	}
	// A probe that cannot run, whatever `copilot` this host happens to have —
	// the case #2340 hit: no CLI installed, only VS Code's shim.
	hooks.Writes.Version.Probe = []string{"irrlicht-no-such-binary-2340"}

	svc, log := newGateService()
	svc.runClosureEffect(pendingEffect{"copilot", hooks, permission.StateGranted})

	if _, err := os.Stat(filepath.Join(home, "hooks", "irrlicht.json")); err != nil {
		t.Errorf("hooks/irrlicht.json was not written for a session stamped 0.0.0: %v; errors: %v",
			err, log.errors)
	}
	if log.errorMentioning("0.0.0") {
		t.Errorf("the placeholder was graded as a version; errors: %v", log.errors)
	}
}

// TestHookVersionGate_RealCodexDeclarationRefusesOldCLI is the composition
// test: the REAL adapter declaration driven through the REAL service, asserting
// nothing lands on disk. Every other test here mocks one side or the other —
// the adapter tests call gate.Permits directly, and the tests above use a
// synthetic permission — so without this, a wiring regression between the two
// (the service reading the wrong field, an adapter dropping its Version block)
// would leave every test green.
//
// It replaces the end-to-end coverage that codex's TestApplyCodexHooks_VersionGate
// had before #1365 moved the gate out of the adapter.
func TestHookVersionGate_RealCodexDeclarationRefusesOldCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	sessions := filepath.Join(home, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatalf("mkdir sessions: %v", err)
	}
	meta := `{"type":"session_meta","payload":{"id":"s1","cli_version":"0.100.0"}}` + "\n"
	if err := os.WriteFile(filepath.Join(sessions, "s1.jsonl"), []byte(meta), 0o600); err != nil {
		t.Fatalf("write session: %v", err)
	}

	// Selected by KEY, not by "declares a managed file". Since #1383 every
	// file-writing permission declares one, so `p.Writes != nil` no longer
	// identifies the hooks permission — a second one on codex would silently
	// retarget this test and nil-deref on Version below. The two hookversion
	// contract tests select the same way.
	var hooks agent.Permission
	for _, p := range codex.Agent().Permissions {
		if p.Key == codex.PermissionKeyHooks {
			hooks = p
			break
		}
	}
	if hooks.Key == "" {
		t.Fatal("codex declares no hooks permission")
	}
	if hooks.Writes == nil || hooks.Writes.Version == nil {
		t.Fatal("codex's hooks permission declares no version gate")
	}
	if len(hooks.Writes.Version.Probe) == 0 {
		t.Fatal("codex declares no probe; the line below would be hiding its absence")
	}
	// Pin the version to the passive source. Left alone, the stale-transcript
	// path would confirm against the real `codex` on the developer's machine
	// (shouldConfirmByProbe, and correctly so — it is newer than 0.100.0), which
	// makes the outcome depend on what happens to be installed. Everything else
	// here is the real declaration: floor, Observed, Path, Apply.
	hooks.Writes.Version.Probe = nil

	svc, log := newGateService()
	svc.runClosureEffect(pendingEffect{"codex", hooks, permission.StateGranted})

	if _, err := os.Stat(filepath.Join(home, "hooks.json")); !os.IsNotExist(err) {
		t.Errorf("hooks.json was written under %s for a Codex reporting 0.100.0 — "+
			"the real declaration and the real service did not compose into a refusal", home)
	}
	if !log.errorMentioning("0.100.0") {
		t.Errorf("no logged reason naming the installed version; errors were %v", log.errors)
	}
}

// TestHookVersionGate_RefusalIsRecordedAsAnEffectError is the #1365 x #1362
// join. The gate deliberately produces an ordinary effect error rather than a
// separate "skipped" concept, so the refusal rides the mechanism #1379 landed:
// it is stored in effectErrs, which Snapshot exposes as EffectError and both
// wizards render as "granted but NOT applied, because <reason>".
//
// Without this the two features are only adjacent — the gate could refuse into
// the log while the wizard still showed a clean "granted", which is the exact
// state #1365 was filed about.
func TestHookVersionGate_RefusalIsRecordedAsAnEffectError(t *testing.T) {
	applied := false
	svc, _ := newGateService()
	p := gatedHooksPermission("2.1.122", "2.1.121", &applied)

	grant(svc, p)

	got := svc.effectErrs[effectKey("test-agent", "hooks")]
	if got == "" {
		t.Fatal("refusal was not recorded as an EffectError — the wizard would render a " +
			"clean \"granted\" for a permission that installed nothing (#1362/#1365)")
	}
	if !strings.Contains(got, "2.1.121") || !strings.Contains(got, "2.1.122") {
		t.Errorf("recorded EffectError %q does not name both versions", got)
	}
	// The recorded failure is also what makes the refusal's advice actionable:
	// planAnswerLocked re-runs the effect when a re-answer finds one.
	svc.mu.Lock()
	retries := svc.effectFailedLocked("test-agent", "hooks")
	svc.mu.Unlock()
	if !retries {
		t.Error("a recorded refusal does not mark the permission for retry, so " +
			"\"upgrade the CLI and grant again\" would not actually re-run the install")
	}
}

// TestHookVersionGate_SuccessClearsAnEarlierRefusal pins the other half: after
// the user upgrades and re-grants, the stale "too old" reason must not linger
// on a permission that is now installed.
func TestHookVersionGate_SuccessClearsAnEarlierRefusal(t *testing.T) {
	applied := false
	svc, _ := newGateService()

	grant(svc, gatedHooksPermission("2.1.122", "2.1.121", &applied)) // too old
	grant(svc, gatedHooksPermission("2.1.122", "2.1.226", &applied)) // upgraded

	if !applied {
		t.Fatal("install did not run after the CLI was upgraded")
	}
	if got := svc.effectErrs[effectKey("test-agent", "hooks")]; got != "" {
		t.Errorf("stale refusal %q survived a successful install", got)
	}
}

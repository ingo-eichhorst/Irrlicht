package main

import (
	"fmt"
	"io"
	"log"
	"os"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/domain/permission"
	"irrlicht/core/ports/outbound"
)

// uninstallHooks removes irrlicht's hooks from every agent config file the
// adapter registry declares and, for each adapter whose hooks permission was
// previously granted, records the explicit opt-out in the consent store (#570)
// — a persisted "granted" would otherwise re-install the hooks on the next
// daemon start (via the Apply closure), silently reverting this decision.
//
// The set comes from agents.HookConfigs rather than a literal list: an adapter
// missing from that list would keep its entries in the user's real config
// permanently after an uninstall, firing on every turn at a dead port, with
// nothing to tell the user where they came from (#1357).
//
// HookConfigs is the HOOKS slice of the managed-file projection #1383 widened.
// The narrowing is what keeps this command's name true: the catalog also
// declares the CLAUDE.md instruction blocks and the kitty remote-control block,
// and running their uninstallers from here would revoke capabilities the user
// asked nothing about. Revoking those is the permission wizard's job — this
// command is the escape hatch for the one case the wizard cannot reach, hook
// entries left in an agent config pointing at a daemon that is gone.
func uninstallHooks() {
	configs, err := agents.HookConfigs(declaredConsentCatalog())
	if err != nil {
		log.Fatalf("failed to resolve the agent config files to uninstall from: %v", err)
	}
	home, _ := os.UserHomeDir()
	failed := uninstallHookConfigs(os.Stdout, configs, filesystem.NewPermissionStore(dataDir(home)))
	// Tell a daemon that is already running to re-read the store (#1425).
	// Without it the store says "denied" while the live daemon's in-memory
	// consent still says "granted", and #1372's re-verification loop puts the
	// entries back within one interval. Runs even when an uninstaller failed:
	// denyHooksPermissions has already written whatever it was going to write,
	// and a partially-uninstalled config is exactly the state in which a stale
	// daemon re-installing the rest is most confusing.
	notifyDaemonConsentChanged(os.Stdout, hooksNoun)
	if failed > 0 {
		os.Exit(1)
	}
}

// uninstallHookConfigs is uninstallManagedFiles bound to the hooks noun — see
// there for why one adapter's failure must not end the run. Kept as a named
// seam because managedfiles_test.go's cases drive the hooks path through it
// with a fake store.
func uninstallHookConfigs(w io.Writer, configs []agents.ManagedUserFile, store outbound.PermissionStore) int {
	return uninstallManagedFiles(w, configs, store, hooksNoun)
}

// managedFileNoun is what one uninstall command calls the thing it removes, in
// the two sentences that name it. It exists so uninstallManagedFiles can be
// shared by --uninstall-hooks and --uninstall-task-eta without either of them
// telling the user it removed the other one's content.
type managedFileNoun struct {
	// content names what comes OUT of the file: "hooks", "managed blocks".
	content string
	// permissions names the consent being withdrawn, in the "Recorded the …
	// permission(s) as denied" line: "hooks", "instructions".
	permissions string
}

var (
	hooksNoun        = managedFileNoun{content: "hooks", permissions: "hooks"}
	instructionsNoun = managedFileNoun{content: "managed blocks", permissions: "instructions"}
)

// uninstallManagedFiles runs every declared uninstaller for one permission key
// and then records the matching permissions as denied. It returns how many
// uninstallers failed.
//
// One adapter's failure must not end the run. `hookjson` deliberately refuses
// to rewrite a config file it cannot parse, so a single hand-edited
// ~/.claude/settings.json used to abort the whole command — leaving every LATER
// adapter's entries firing at a dead port, and (because the consent block never
// ran) leaving their permissions still granted, so the next daemon start
// re-installed them via the Apply closure. That is precisely the #570
// regression this function exists to prevent, and the registry projection only
// widens the window as adapters are added.
func uninstallManagedFiles(w io.Writer, configs []agents.ManagedUserFile, store outbound.PermissionStore, noun managedFileNoun) int {
	failed := 0
	for _, c := range configs {
		if !reportUninstall(w, c.Path, c.Uninstall, noun.content) {
			failed++
		}
	}

	denyGrantedPermissions(w, configs, store, noun.permissions)
	return failed
}

// denyGrantedPermissions records every permission in configs that had been
// granted as explicitly denied. Without it a persisted "granted" re-runs the
// Apply closure on the next daemon start and silently undoes the uninstall
// (#570) — for hooks that is the entries back in the agent's config, for
// instructions the managed blocks back in the user's own CLAUDE.md. A
// permission that was never granted is left alone: turning a pending answer
// into a denial would stop the wizard ever asking about it.
//
// It writes only the (Adapter, Key) pairs it was handed, which is why the
// caller passes a NARROWED projection. Handing it agents.ManagedUserFiles would
// make either uninstall command revoke every capability irrlicht has.
func denyGrantedPermissions(w io.Writer, configs []agents.ManagedUserFile, store outbound.PermissionStore, noun string) {
	set, err := store.Load()
	if err != nil {
		return
	}
	denied := false
	for _, c := range configs {
		if set.Get(c.Adapter, c.Key) == permission.StateGranted {
			set.Put(c.Adapter, c.Key, permission.StateDenied)
			denied = true
		}
	}
	if !denied {
		return
	}
	if err := store.Save(set); err != nil {
		fmt.Fprintf(w, "warning: failed to record %s permission(s) as denied: %v\n", noun, err)
		return
	}
	fmt.Fprintf(w, "Recorded the %s permission(s) as denied (re-grant via the permission wizard)\n", noun)
}

// printManagedFiles writes the resolved absolute path of every shared,
// user-owned file irrlicht writes, one per line.
//
// It exists for the onboarding recording rig (#1357, widened by #1383): a
// recording daemon runs IRRLICHT_PERMISSION_MODE=grant-all against the user's
// REAL $HOME, which exercises EVERY modify permission's Apply closure — the
// hook installers, the CLAUDE.md instruction blocks, the kitty remote-control
// patch. Those paths follow $HOME, not IRRLICHT_HOME, so IRRLICHT_ONBOARD_HOME
// does not isolate them and the rig has to back them up before spawning the
// daemon. Asking the daemon is the only way that list cannot drift from the
// permissions that actually write them.
//
// It projects the full consent catalog rather than agents.All(): the kitty
// patch is one of the daemon-wide declarations appended outside the adapter
// registry (consentCatalog lists them), and projecting only the registry is
// how it stayed unprotected.
//
// An empty result is an error, not an empty list: the rig would read "nothing
// to protect" as success and record over the user's files unprotected.
//
// Renamed from --print-hook-configs with the concept (#1383). The rig is its
// only consumer, and precheck.sh rebuilds the daemon before every recording
// run, so the two travel together.
func printManagedFiles(w io.Writer) error {
	files, err := agents.ManagedUserFiles(declaredConsentCatalog())
	if err != nil {
		return fmt.Errorf("failed to resolve the shared user files irrlicht writes: %w", err)
	}
	if len(files) == 0 {
		return fmt.Errorf("no permission declares a managed user file")
	}
	writeManagedFilePaths(w, files)
	return nil
}

// writeManagedFilePaths prints each distinct path once, flattening every
// entry's Path AND its Also files (#1718) onto the same one-line-per-file
// stream: the rig's managed_file_paths() backs up and restores whatever this
// prints, one file per line, with no notion of "these two lines are one
// permission" — an Also file left out of this flatten would never be
// snapshotted before grant-all can write it and never restored after, exactly
// the gap #1449's guard exists to keep from being silent. The dedup is
// load-bearing rather than cosmetic: the rig keys its backups by line index, so
// a path listed twice would be backed up under two indices and restored twice.
// Since #1383 the shipped catalog actually produces a duplicate — claudecode's
// hooks and statusline permissions both declare ~/.claude/settings.json — so
// this is exercised by the real registry rather than only by a synthetic case.
func writeManagedFilePaths(w io.Writer, configs []agents.ManagedUserFile) {
	seen := make(map[string]bool, len(configs))
	writePath := func(path string) {
		if seen[path] {
			return
		}
		seen[path] = true
		fmt.Fprintln(w, path)
	}
	for _, c := range configs {
		writePath(c.Path)
		for _, also := range c.Also {
			writePath(also)
		}
	}
}

// printAdvisoryFiles writes one "<path>\t<reason>" line for every declared
// agent.AdvisoryWrite (issue #1748) — paths an Apply is known to write that
// hold no irrlicht content, are unverified outside their declared platform, or
// are otherwise unsafe to snapshot/restore (kiro-cli's own agent-identity
// sqlite store is the motivating, and today only, case).
//
// Kept a SEPARATE flag from --print-managed-files rather than a second section
// of the same stream: writeManagedFilePaths' own doc states the rig's
// managed_file_paths() backs up and restores whatever that prints, ONE FILE
// PER LINE, keyed by line index, with no notion of "this line means something
// different" — folding a path+reason pair into that stream would make the rig
// try to back up a line that is not a bare path, or silently misindex every
// path after it.
//
// An empty result is NOT an error here, unlike printManagedFiles: advisory
// declarations are inherently optional (most permissions have none, and an
// entry itself may resolve on only one platform), so "nothing to report"
// is the ordinary case rather than a sign the safety net is off.
func printAdvisoryFiles(w io.Writer) error {
	files, err := agents.AdvisoryFiles(declaredConsentCatalog())
	if err != nil {
		return fmt.Errorf("failed to resolve advisory files: %w", err)
	}
	writeAdvisoryFiles(w, files)
	return nil
}

// writeAdvisoryFiles prints one tab-separated "<path>\t<reason>" line per
// entry. Not deduplicated like writeManagedFilePaths: unlike Path/Also, two
// advisory entries naming the same path with different reasons is not a
// contradiction worth hiding, and there is exactly one declaration today.
func writeAdvisoryFiles(w io.Writer, files []agents.AdvisoryFile) {
	for _, f := range files {
		fmt.Fprintf(w, "%s\t%s\n", f.Path, f.Reason)
	}
}

// reportUninstall runs one adapter's hook uninstaller and prints whether it
// removed anything. path is the file the adapter itself resolved, so a
// CODEX_HOME user is told which file was actually cleaned rather than the
// default one.
//
// It reports whether the uninstall succeeded; a failure is printed and returned
// rather than fatal, so the caller can still clean up every other adapter.
func reportUninstall(w io.Writer, path string, uninstall func() (bool, error), noun string) bool {
	modified, err := uninstall()
	if err != nil {
		fmt.Fprintf(w, "warning: failed to uninstall %s from %s: %v\n", noun, path, err)
		return false
	}
	if modified {
		fmt.Fprintf(w, "Removed irrlicht %s from %s\n", noun, path)
	} else {
		fmt.Fprintf(w, "No irrlicht %s found in %s\n", noun, path)
	}
	return true
}

// uninstallTaskEtaBlocks removes every irrlicht-managed instruction block from
// the user's own instruction file (~/.claude/CLAUDE.md) and records the
// matching consent as denied. The set of blocks is the adapter's, not restated
// here: this used to name task-eta and task-summary by hand and so silently
// left the task-question block behind (#1377).
//
// The deny is the whole of #1437, and it is the sibling of the one
// --uninstall-hooks does. Removing the blocks alone left claude-code/instructions
// reading "granted", and PermissionService.Start re-runs Apply for every granted
// permission at boot — so the blocks were written straight back into the user's
// file on the next daemon start. That is #570's regression on the flag next
// door to the one #1425 fixed.
//
// It goes through the InstructionConfigs projection rather than calling
// claudecode.UninstallInstructionBlocks directly for the reason the projection's
// own doc gives: the projection carries the (Adapter, Key) pair the deny needs,
// and calling the adapter by hand is precisely what let the two commands
// diverge. The narrowing keeps the name true — a command called
// --uninstall-task-eta must not take the hook entries with it.
//
// The remaining asymmetry with --uninstall-hooks is the file, and it is why
// nothing here widens: CLAUDE.md is USER-AUTHORED. UninstallInstructionBlocks
// cuts only well-formed BEGIN/END sentinel pairs and preserves surrounding
// content byte-for-byte, so a wrong removal here would cost the user their own
// prose rather than a config entry we wrote.
func uninstallTaskEtaBlocks() {
	configs, err := agents.InstructionConfigs(declaredConsentCatalog())
	if err != nil {
		log.Fatalf("failed to resolve the instruction files to uninstall from: %v", err)
	}
	home, _ := os.UserHomeDir()
	failed := uninstallManagedFiles(os.Stdout, configs, filesystem.NewPermissionStore(dataDir(home)), instructionsNoun)
	// Tell a daemon that is already running to re-read the store (#1425).
	// Without it the store says "denied" while the live daemon's in-memory
	// consent still says "granted" — and unlike the hooks path there is no
	// re-verification loop to make that visible, so the blocks simply return at
	// the next start with nothing having reported a disagreement. Runs even
	// when an uninstaller failed, for the reason uninstallHooks gives. The noun
	// travels with it so the advisory lines name the managed blocks rather than
	// sending the user off to inspect their hook config.
	notifyDaemonConsentChanged(os.Stdout, instructionsNoun)
	if failed > 0 {
		os.Exit(1)
	}
}

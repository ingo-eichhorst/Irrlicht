package main

import (
	"fmt"
	"os"
	"runtime"
	"strings"

	"irrlicht/core/pkg/hookbeacon"
)

func hasFlag(name string) bool {
	return hasFlagIn(os.Args[1:], name)
}

// hasFlagIn is hasFlag over an explicit argument list, so selectAction is a pure
// function of argv and its ORDER can be tested without building a binary.
func hasFlagIn(args []string, name string) bool {
	for _, arg := range args {
		if arg == name {
			return true
		}
	}
	return false
}

// knownFlags is the complete set of flags irrlichd accepts, and it IS the
// parser: selectAction rejects any flag-shaped argument absent from this list
// rather than falling through to the daemon, so a typo fails loudly instead of
// starting a daemon in a subtly wrong configuration (#1417). `irrlichd --recrod`
// used to start a daemon with recording off and say nothing.
//
// Two entries do not appear in selectAction's dispatch switch: --record is read
// much later, by runDaemon via hasFlag, and -v is an alias of --version. Any
// future flag read by a bare hasFlag() call must be added here too, or it will
// be rejected before its reader ever runs —
// TestKnownFlagsCoversEveryFlagTheDaemonReads is the tripwire for that, and it
// reads the package's source rather than trusting a second hand-kept list.
var knownFlags = []string{
	"--record",
	"--version",
	"-v",
	"--diagnose",
	"--uninstall-hooks",
	"--print-managed-files",
	"--print-advisory-files",
	"--uninstall-task-eta",
}

// isFlagShaped classifies one argument, and it is deliberately the ONLY place
// that classification is written.
//
// firstUnknownFlag and firstPositional are exact complements over this
// predicate: every argument is empty (skipped by both), flag-shaped, or a
// positional. Two hand-kept copies of the test could drift, and the failure
// would be silent in the worst direction — an argument that is neither, and so
// reaches the daemon unexamined, which is the whole of what #1417 closed.
func isFlagShaped(arg string) bool {
	return strings.HasPrefix(arg, "-")
}

// firstUnknownFlag returns the first flag-shaped argument absent from knownFlags.
//
// This is what makes --record=1 an unknown FLAG rather than a silently ignored
// one: no irrlichd flag takes a value, so the = form has never done anything.
func firstUnknownFlag(args []string) (string, bool) {
	for _, arg := range args {
		if arg == "" || !isFlagShaped(arg) {
			continue
		}
		if !hasFlagIn(knownFlags, arg) {
			return arg, true
		}
	}
	return "", false
}

// unknownFlagMessage is the whole of what an unknown flag prints. Pure, so the
// wording — which must NAME the offending flag, the point of #1417 — is testable
// without building a binary.
func unknownFlagMessage(name string) string {
	return fmt.Sprintf("irrlichd: unknown flag %q\nknown flags: %s\n", name, strings.Join(knownFlags, " "))
}

// unknownSubcommandMessage is its counterpart for a positional token (#1373).
func unknownSubcommandMessage(name string) string {
	return fmt.Sprintf("irrlichd: unknown subcommand %q\n", name)
}

// reject is the shared tail of the two branches that refuse a command line.
//
// The message goes to stderr and NOTHING goes to stdout, which is a contract
// rather than a style choice. Either branch can be reached by a hook-shaped
// invocation on a future binary that renamed the verb or the flag out from
// under an installed hook line, and there an empty stdout is what keeps the
// non-zero exit from reading as a "deny" decision to a fail-closed pre-tool
// hook. Stated once here so the two callers cannot drift apart on it.
func reject(msg string) int {
	fmt.Fprint(os.Stderr, msg)
	return 2
}

// cliAction is what one irrlichd command line selects.
type cliAction int

const (
	actionBeacon cliAction = iota
	actionVersion
	actionUninstallHooks
	actionPrintManagedFiles
	actionPrintAdvisoryFiles
	actionUninstallTaskEta
	actionDiagnose
	actionUnknownFlag
	actionUnknownSubcommand
	actionRunDaemon
)

// selectAction resolves a command line to the one thing irrlichd will do.
//
// The order is part of the contract, not an implementation detail, and two
// positions in it are load-bearing:
//
//   - The beacon is FIRST, ahead of --version. Every installed beacon command
//     line LEADS with --version as a guard against an older irrlichd starting a
//     daemon instead of posting a hook (see hookbeacon.LegacyGuardToken, which
//     records why the guard has to lead rather than trail). Moving the version
//     check back in front would turn every installed beacon into a version
//     banner — silently, since the beacon is not supposed to say anything on a
//     healthy path either.
//   - actionUnknownFlag is checked AFTER the beacon and BEFORE every other
//     branch. After the beacon because a beacon command line carries tokens no
//     allow-list should judge — the installed form ends in a literal
//     `>/dev/null`, and the adapter segment is arbitrary. Before the rest so a
//     typo is reported even alongside a flag that would otherwise have won:
//     `irrlichd --diagnose --recrod` names --recrod rather than quietly
//     diagnosing. #1412 left this fall-through open deliberately, as out of
//     scope; #1417 closed it.
//   - actionUnknownSubcommand is LAST, and it only fires on a positional token.
//     Between the two, every argument irrlichd receives is now classified: empty,
//     a known flag, an unknown flag, or a positional. Nothing reaches the daemon
//     unexamined, which is the property #1417 asked for.
func selectAction(args []string) cliAction {
	if hookbeacon.IsInvocation(args) {
		return actionBeacon
	}
	if _, ok := firstUnknownFlag(args); ok {
		return actionUnknownFlag
	}
	switch {
	case hasFlagIn(args, "--version"), hasFlagIn(args, "-v"):
		return actionVersion
	case hasFlagIn(args, "--uninstall-hooks"):
		return actionUninstallHooks
	case hasFlagIn(args, "--print-managed-files"):
		return actionPrintManagedFiles
	case hasFlagIn(args, "--print-advisory-files"):
		return actionPrintAdvisoryFiles
	case hasFlagIn(args, "--uninstall-task-eta"):
		return actionUninstallTaskEta
	case hasFlagIn(args, "--diagnose"):
		return actionDiagnose
	}
	if _, ok := firstPositional(args); ok {
		return actionUnknownSubcommand
	}
	return actionRunDaemon
}

// firstPositional returns the first argument that is not flag-shaped.
func firstPositional(args []string) (string, bool) {
	for _, arg := range args {
		if arg == "" || isFlagShaped(arg) {
			continue
		}
		return arg, true
	}
	return "", false
}

// runCLIAction performs every action other than starting the daemon and returns
// the process exit code, so main() stays a two-line dispatch and the actions
// themselves are one flat switch.
func runCLIAction(action cliAction, args []string) int {
	switch action {
	case actionBeacon:
		// Post always returns 0 — that contract is the whole of #1373; see the
		// hookbeacon package doc for what a non-zero exit does to a tool call.
		return hookbeacon.Post(hookbeacon.Options{
			Args:   hookbeacon.InvocationArgs(args),
			Stdin:  os.Stdin,
			Stderr: os.Stderr,
		})
	case actionVersion:
		fmt.Printf("irrlichd version %s\n", Version)
		fmt.Printf("Built with %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	case actionUninstallHooks:
		uninstallHooks()
	case actionPrintManagedFiles:
		if err := printManagedFiles(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	case actionPrintAdvisoryFiles:
		if err := printAdvisoryFiles(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	case actionUninstallTaskEta:
		uninstallTaskEtaBlocks()
	case actionDiagnose:
		runDiagnose()
	case actionUnknownFlag:
		name, _ := firstUnknownFlag(args)
		return reject(unknownFlagMessage(name))
	case actionUnknownSubcommand:
		name, _ := firstPositional(args)
		return reject(unknownSubcommandMessage(name))
	}
	return 0
}

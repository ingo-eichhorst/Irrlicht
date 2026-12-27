//go:build darwin

package processlifecycle

import (
	"context"
	"testing"
)

// TestHostGateAdmitsAChainEndingInATerminalServer is the gate half of #2330: a
// CLI in a tmux pane, a herdr pane or an SSH login has no terminal app among
// its ancestors, because the server its shell runs under is a child of launchd.
//
// The first three chains are the ones `ps -o ppid=,comm=` printed on the
// development host for a process in each of the three, and "u@notty" is what it
// printed for a session without a terminal. The rest are the #784
// locks in the same shape: what is not a terminal server stays rejected, also
// when its name only looks like one or an app sits above it.
func TestHostGateAdmitsAChainEndingInATerminalServer(t *testing.T) {
	const cli, shell, host, above = 100, 200, 300, 400
	const agy = "/opt/homebrew/Caskroom/antigravity-cli/1.6.4,4620199824064512/antigravity"
	tests := []struct {
		name  string
		rows  map[int]procInfoAnswer
		admit bool
	}{
		{"tmux", map[int]procInfoAnswer{
			cli: {ppid: host, cmd: agy}, host: {ppid: 1, cmd: "tmux"}}, true},
		{"herdr", map[int]procInfoAnswer{
			cli: {ppid: shell, cmd: agy}, shell: {ppid: host, cmd: "-zsh"}, host: {ppid: 1, cmd: "/Users/u/.local/bin/herdr"}}, true},
		{"an SSH login", map[int]procInfoAnswer{
			cli: {ppid: shell, cmd: agy}, shell: {ppid: host, cmd: "-zsh"}, host: {ppid: above, cmd: "sshd-session: u@ttys026"}, above: {ppid: 1, cmd: "sshd-session: u [priv]"}}, true},
		{"LOCK: a command over SSH without a terminal", map[int]procInfoAnswer{
			cli: {ppid: host, cmd: agy}, host: {ppid: above, cmd: "sshd-session: u@notty"}, above: {ppid: 1, cmd: "sshd-session: u [priv]"}}, false},
		{"LOCK: an orphan", map[int]procInfoAnswer{
			cli: {ppid: shell, cmd: agy}, shell: {ppid: 1, cmd: "-zsh"}}, false},
		{"LOCK: a background app", map[int]procInfoAnswer{
			cli: {ppid: host, cmd: agy}, host: {ppid: 1, cmd: "/Applications/CodexBar.app/Contents/MacOS/CodexBar"}}, false},
		{"LOCK: a background app above a terminal server", map[int]procInfoAnswer{
			cli: {ppid: host, cmd: agy}, host: {ppid: above, cmd: "tmux"}, above: {ppid: 1, cmd: "/Applications/CodexBar.app/Contents/MacOS/CodexBar"}}, false},
		{"LOCK: a name that only starts like a terminal server", map[int]procInfoAnswer{
			cli: {ppid: host, cmd: agy}, host: {ppid: 1, cmd: "/usr/local/bin/tmuxinator-daemon"}}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			chain := &countingChain{rows: tc.rows, reads: map[int]int{}}
			got := hostGateOutcomeSharingReads(context.Background(), cli, newAncestryReadsVia(chain.read), answering("com.steipete.codexbar"))
			want := hostGateNoKnownHost
			if tc.admit {
				want = hostGateHostMatched
			}
			if got != want {
				t.Errorf("outcome = %q, want %q", got, want)
			}
			if dup := chain.duplicates(); dup != 0 {
				t.Errorf("%d ancestor(s) were read more than once: %v", dup, chain.reads)
			}
		})
	}
}

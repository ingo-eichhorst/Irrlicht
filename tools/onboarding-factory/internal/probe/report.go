package probe

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// WriteFiles writes probe.json and probe.md into dir, which must exist.
func WriteFiles(dir string, rep *Report) error {
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "probe.json"), append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "probe.md"), []byte(Markdown(rep)), 0o600)
}

// rootLabel is how a write's path reads in probe.md.
func rootLabel(root, path string) string {
	switch root {
	case "home":
		return "~/" + path
	case "cwd":
		return "$CWD/" + path
	case "tmp":
		return "$TMPDIR/" + path
	}
	return root + ":" + path
}

// Markdown renders the report for a reader: the create-agent skill, or the
// maintainer deciding what a new adapter must watch.
func Markdown(rep *Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# of probe: %s\n\n", rep.Agent)
	fmt.Fprintf(&b, "- started %s, ended %s\n", rep.StartedAt, rep.EndedAt)
	if len(rep.Argv) > 0 {
		fmt.Fprintf(&b, "- argv: `%s` (from %s)\n", strings.Join(rep.Argv, " "), rep.ArgvSource)
	}
	if rep.PollIntervalMS > 0 {
		fmt.Fprintf(&b, "- file poll interval: %d ms (each action lists the achieved max gap)\n", rep.PollIntervalMS)
	}
	if rep.Error != "" {
		fmt.Fprintf(&b, "\n**ERROR: %s**\n", rep.Error)
	}
	if len(rep.Actions) > 0 {
		writeActions(&b, rep)
	}
	writeLeftovers(&b, rep.Leftover)
	if rep.Smoke != nil {
		writeSmoke(&b, rep.Smoke)
	}
	if len(rep.BlindSpots) > 0 {
		b.WriteString("\n## What this probe cannot see\n\n")
		for _, s := range rep.BlindSpots {
			fmt.Fprintf(&b, "- %s\n", s)
		}
	}
	return b.String()
}

func writeActions(b *strings.Builder, rep *Report) {
	b.WriteString("\n## Actions\n")
	writeAgentExit(b, rep)
	for _, a := range rep.Actions {
		writeAction(b, a)
	}
}

// writeAgentExit says how the agent's process ended, or that phase A stopped
// before it did.
func writeAgentExit(b *strings.Builder, rep *Report) {
	switch {
	case rep.AgentExitedMS != nil:
		how := ""
		switch {
		case rep.AgentExitStatus != nil:
			how = fmt.Sprintf(", with status %d", *rep.AgentExitStatus)
		case rep.AgentExitSignal != "":
			how = ", killed by signal " + rep.AgentExitSignal
		}
		fmt.Fprintf(b, "\nThe agent's process exited %d ms into the %s action%s.\n", *rep.AgentExitedMS, rep.AgentExitedDuring, how)
	case rep.StoppedDuring != "":
		fmt.Fprintf(b, "\nThe probe stopped early, during the %s action, on the error above, before the agent's process was seen to exit.\n", rep.StoppedDuring)
	default:
		// Every action ran: an error is phase B's or teardown's, and the
		// ERROR line above names it.
		b.WriteString("\nThe agent's process was still alive when the probe ended it.\n")
	}
}

func writeAction(b *strings.Builder, a Action) {
	fmt.Fprintf(b, "\n### %s\n\n", a.Name)
	if a.Skipped != "" {
		fmt.Fprintf(b, "Not sent (%s): %s.\n", a.Sent, a.Skipped)
		return
	}
	fmt.Fprintf(b, "Sent: %s. Window %d ms, %d polls, max poll gap %d ms. Agent alive at end: %v.\n",
		a.Sent, a.WindowMS, a.Polls, a.MaxPollGapMS, a.AgentAliveAtEnd)
	for _, e := range a.Errors {
		fmt.Fprintf(b, "\n- error: %s\n", e)
	}
	if len(a.Writes) == 0 {
		b.WriteString("\nNo writes under the watched roots.\n")
	} else {
		b.WriteString("\n| ms (bracket) | kind | type | path | events | size |\n|---|---|---|---|---|---|\n")
		for _, w := range a.Writes {
			fmt.Fprintf(b, "| %d..%d | %s | %s | `%s` | %d | %d |\n",
				w.EarliestMS, w.LatencyMS, w.Kind, w.Type, rootLabel(w.Root, w.Path), w.Events, w.Size)
		}
	}
	for _, u := range a.Unreadable {
		fmt.Fprintf(b, "\n- INCOMPLETE, could not read: %s\n", u)
	}
	if len(a.Processes) > 0 {
		b.WriteString("\n| pid | ppid | pgid | first seen ms | alive at end | command |\n|---|---|---|---|---|---|\n")
		for _, p := range a.Processes {
			fmt.Fprintf(b, "| %d | %d | %d | %d | %v | `%s` |\n", p.PID, p.PPID, p.PGID, p.FirstSeenMS, p.AliveAtEnd, mdCell(command(p)))
		}
	}
	if a.PaneTail != "" {
		fmt.Fprintf(b, "\nPane at the end of the window:\n\n```text\n%s\n```\n", a.PaneTail)
	}
}

func writeLeftovers(b *strings.Builder, left []Leftover) {
	if len(left) == 0 {
		return
	}
	b.WriteString("\n## Still running after the tmux session ended\n\n")
	for _, l := range left {
		outcome := "killed"
		if !l.Killed {
			outcome = "NOT killed: " + l.NotKilled
		}
		fmt.Fprintf(b, "- %d `%s` — %s\n", l.PID, mdCell(l.command()), outcome)
	}
}

func writeSmoke(b *strings.Builder, sm *Smoke) {
	b.WriteString("\n## Driver primitives\n\n")
	if sm.Skipped != "" {
		fmt.Fprintf(b, "Skipped: %s\n", sm.Skipped)
		return
	}
	fmt.Fprintf(b, "Driver `%s`, DRIVE_ELICITS: `%s`.\n\n", sm.Driver, strings.Join(sm.Elicits, " "))
	b.WriteString("| primitive | result | ran | why |\n|---|---|---|---|\n")
	for _, p := range sm.Primitives {
		fmt.Fprintf(b, "| %s | %s | %v | %s |\n", p.Name, p.Result, p.Ran, mdCell(p.Reason))
	}
	if sm.Note != "" {
		fmt.Fprintf(b, "\n%s\n", sm.Note)
	}
	for _, p := range sm.Primitives {
		if p.Ran && p.LogExcerpt != "" {
			fmt.Fprintf(b, "\n%s driver log (tail):\n\n```text\n%s\n```\n", p.Name, p.LogExcerpt)
		}
	}
}

// command is a process's command line, or its name when ps listed the process
// in its structure call but it had exited before the args call.
func command(p Process) string {
	if p.Args != "" {
		return p.Args
	}
	return p.Comm
}

var mdCellReplacer = strings.NewReplacer("|", `\|`, "\n", " ", "`", "'")

// mdCell keeps a value on one table row.
func mdCell(s string) string { return mdCellReplacer.Replace(s) }

package agent

// PIDDiscoverFunc discovers the PID owning a session. Each adapter provides
// its own implementation (e.g. CWD-based for Claude Code, transcript-writer
// for Codex/Pi). The disambiguate callback selects one PID when multiple
// candidates match.
type PIDDiscoverFunc func(cwd, transcriptPath string, disambiguate func([]int) int) (int, error)

// SharedPIDOwnerFunc confirms that one session still owns a PID that another
// root session also uses. An inconclusive read must return false.
type SharedPIDOwnerFunc func(cwd, transcriptPath string, pid int) bool

// ReleasedPIDFunc reports that pid verifiably no longer holds this session's
// transcript, for an agent whose sessions live inside a long-running host
// process that outlives them (#2080). Only a definitive "does not hold" may
// return true; a probe that could not run, or a transcript still held, must
// return false — "could not ask" is not "released".
type ReleasedPIDFunc func(cwd, transcriptPath string, pid int) bool

// PIDClaimFunc reports whether a session may have pid, the process PIDForSession
// named for it, judged by the agent's own files (#2330). holderPath is the
// transcript of a root of the same agent that holds the process now, and is
// replaced on a yes; it is empty when none does. A lookup that could not run must
// return false, because a yes can delete the holder's row.
type PIDClaimFunc func(pid int, transcriptPath, holderPath string) bool

// LauncherPIDFunc names the process whose environment and controlling
// terminal should feed a session's launcher (terminal/IDE identity, used for
// click-to-focus) when the session is bound to pid, for an agent whose
// sessions live in a host process the user never talks to (#2083). It
// returns 0 to keep pid, which is also the answer whenever it cannot decide.
// It never changes the session's PID: liveness and the same-PID policy stay
// on pid.
type LauncherPIDFunc func(cwd, transcriptPath string, pid int) int

// ClientPIDsFunc lists the live processes in cwd through which a user may be
// talking to a session hosted by hostPID (#2233). A host that no such process
// drives has none. When it could not look it returns an error, never a short
// list: the caller ends a session when the last process it lists is gone.
type ClientPIDsFunc func(cwd string, hostPID int) ([]int, error)

package processlifecycle

import (
	"context"
	"sync"
	"time"

	"irrlicht/core/domain/agent"
)

// defaultInterval is the polling interval used when none is specified.
const defaultInterval = 1 * time.Second

// backoffInterval is the slower polling interval used when the PID set is stable.
const backoffInterval = 5 * time.Second

// stableThreshold is the number of consecutive stable polls before backing off.
const stableThreshold = 5

// Scanner polls for agent processes and emits synthetic EventNewSession /
// EventRemoved events so the session can be shown before the first message.
// It implements inbound.Watcher.
type Scanner struct {
	processName        string         // exact process name matched by pgrep -x
	commandLineMatch   string         // if non-empty, used with pgrep -f instead of -x ProcessName
	transcriptFilename string         // if non-empty, scanner checks <CWD>/<filename> for the real transcript
	adapter            string         // adapter label placed on emitted events
	identity           agent.Identity // populated via WithIdentity
	interval           time.Duration

	// sessionChecker is an optional function that reports whether a real
	// (non-proc) session for the given projectDir and PID already exists.
	// Callers typically delegate to HasRealSessionForPID.
	sessionChecker func(projectDir string, pid int) bool

	// argvFilter is an optional per-adapter predicate that excludes a matched
	// PID by inspecting its argv. Set via WithArgvFilter from the adapter's
	// Process.SkipsPreSession (its ExcludeArgv or SessionHostArgv). When it
	// returns true the scanner mints no pre-session for that PID — the binary
	// matched but it's infrastructure (e.g. a background daemon/wrapper running
	// the same binary, or the host of other processes' sessions), not a
	// session. Keeping the predicate here (not in poll's matcher) keeps the
	// scanner generic; the format-specific argv shapes live in the adapter.
	argvFilter func(argv []string) bool
	// pidFilter checks process ownership that can change while a PID is live.
	// Unlike argvFilter, its verdict is checked on every poll.
	pidFilter func(pid int) bool

	mu      sync.Mutex
	tracked map[int]trackedProc // pid → pre-session

	// argvVerdicts caches the per-PID argvFilter verdict — argv is immutable
	// for a process's lifetime, so each PID pays at most one ArgvOf read.
	// poll prunes entries whose PID no longer matches, so a recycled PID
	// cannot inherit a stale verdict. See argvExcluded.
	argvVerdicts map[int]bool
	pidExcluded  map[int]bool
	subs         []chan agent.Event

	// Adaptive backoff: back off to backoffInterval when PID set is stable.
	lastPIDCount int
	stablePolls  int
}

// NewScanner creates a Scanner for the given agent process.
//   - processName: exact binary name, e.g. "claude"
//   - adapter:     adapter label, e.g. "claude-code"
//   - interval:    how often to poll; pass 0 to use defaultInterval
//
// For agents whose process name on disk differs from their CLI name (e.g.
// Python tools launched via a wrapper), use WithCommandLineMatch to switch
// to a pgrep -f pattern.
func NewScanner(processName, adapter string, interval time.Duration) *Scanner {
	if interval <= 0 {
		interval = defaultInterval
	}
	return &Scanner{
		processName:  processName,
		adapter:      adapter,
		interval:     interval,
		tracked:      make(map[int]trackedProc),
		argvVerdicts: make(map[int]bool),
		pidExcluded:  make(map[int]bool),
	}
}

// WithCommandLineMatch switches the scanner from `pgrep -x ProcessName` to
// `pgrep -f <pattern>`. Use for agents whose actual OS process is a wrapper
// (e.g. python launching aider). Returns the scanner for chaining.
func (s *Scanner) WithCommandLineMatch(pattern string) *Scanner {
	s.commandLineMatch = pattern
	return s
}

// WithIdentity sets the full agent.Identity for this scanner so it
// satisfies inbound.Watcher. Returns the scanner for chaining.
func (s *Scanner) WithIdentity(id agent.Identity) *Scanner {
	s.identity = id
	return s
}

// Identity returns the agent.Identity supplied via WithIdentity, or the
// zero value if WithIdentity was never called.
func (s *Scanner) Identity() agent.Identity {
	return s.identity
}

// WithTranscriptFilename tells the scanner to additionally probe each
// detected process's CWD for a fixed filename (e.g.
// ".aider.chat.history.md") and emit an EventNewSession with the real
// transcript path when the file appears. Use for agents that write
// transcripts per-project rather than under a fixed RootDir.
func (s *Scanner) WithTranscriptFilename(name string) *Scanner {
	s.transcriptFilename = name
	return s
}

// WithSessionChecker sets a function that reports whether a real
// (non-proc) session exists for the given projectDir and PID. It is the
// sole signal used by hasActiveSession to decide whether a pre-session is
// redundant — discriminating by PID is what prevents historical sessions
// (GH #113) and concurrently-active neighbour sessions from suppressing
// new pre-sessions for freshly-opened processes.
func (s *Scanner) WithSessionChecker(fn func(projectDir string, pid int) bool) *Scanner {
	s.sessionChecker = fn
	return s
}

// WithArgvFilter sets a per-adapter predicate that excludes a matched PID by
// its argv (the adapter's Process.SkipsPreSession). When fn reports true the
// scanner skips the PID entirely — no pre-session is minted and it is never
// tracked. Returns the scanner for chaining.
func (s *Scanner) WithArgvFilter(fn func(argv []string) bool) *Scanner {
	s.argvFilter = fn
	return s
}

// WithPIDFilter excludes a process while fn confirms another visible session
// owns it. The filter is rechecked so an unreadable parent or revoked consent
// restores the native pre-session on a later poll.
func (s *Scanner) WithPIDFilter(fn func(pid int) bool) *Scanner {
	s.pidFilter = fn
	return s
}

// Watch begins polling. It runs an immediate scan then continues on the
// configured interval until ctx is cancelled. The interval backs off from
// defaultInterval to backoffInterval when the PID set is stable.
func (s *Scanner) Watch(ctx context.Context) error {
	s.poll()

	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	currentInterval := s.interval

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			s.poll()

			// Adaptive backoff: count how many polls the PID set stayed the same.
			s.mu.Lock()
			pidCount := len(s.tracked)
			s.mu.Unlock()

			if pidCount == s.lastPIDCount {
				s.stablePolls++
			} else {
				s.stablePolls = 0
				s.lastPIDCount = pidCount
			}

			var targetInterval time.Duration
			if s.stablePolls >= stableThreshold {
				targetInterval = backoffInterval
			} else {
				targetInterval = s.interval
			}
			if targetInterval != currentInterval {
				ticker.Reset(targetInterval)
				currentInterval = targetInterval
			}
		}
	}
}

// Subscribe returns a channel that receives agent events from this scanner.
func (s *Scanner) Subscribe() <-chan agent.Event {
	ch := make(chan agent.Event, 4)
	s.mu.Lock()
	s.subs = append(s.subs, ch)
	// A new subscriber may need removals that older subscribers received.
	// Repeat them on the next poll; removal by session ID is idempotent.
	clear(s.pidExcluded)
	s.mu.Unlock()
	return ch
}

// Unsubscribe removes a previously subscribed channel and closes it.
func (s *Scanner) Unsubscribe(ch <-chan agent.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, c := range s.subs {
		if c == ch {
			s.subs = append(s.subs[:i], s.subs[i+1:]...)
			close(c)
			return
		}
	}
}

// poll runs one detection cycle: finds live processes, emits new-session events
// for newcomers without transcripts, and removes pre-sessions that have exited
// or whose real transcript has appeared.
func (s *Scanner) poll() {
	pids, err := s.findMatchingPIDs()
	if err != nil {
		return
	}

	live := make(map[int]bool, len(pids))
	for _, pid := range pids {
		live[pid] = true
	}

	for _, pid := range pids {
		s.handleMatchedPID(pid, live)
	}

	s.probeCWDResidentTranscripts()
	s.handleExitedPIDs(live)
	s.pruneArgvVerdicts(pids)
	s.prunePIDExcluded(pids)
}

// findMatchingPIDs finds the PIDs currently matching this scanner's process
// name or command-line pattern.
func (s *Scanner) findMatchingPIDs() ([]int, error) {
	if s.commandLineMatch != "" {
		return osProc.FindByCmdline(s.commandLineMatch)
	}
	return osProc.FindByName(s.processName)
}

// broadcast sends an event to all subscribers non-blocking (drops if full).
func (s *Scanner) broadcast(ev agent.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ch := range s.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

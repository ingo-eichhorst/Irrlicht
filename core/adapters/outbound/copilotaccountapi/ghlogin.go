package copilotaccountapi

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"irrlicht/core/pkg/pathutil"
	"irrlicht/core/pkg/shellout"
	outbound "irrlicht/core/ports/outbound"
)

// credentialUnavailable starts every failure of a login read.
const credentialUnavailable = "copilotaccountapi: credential unavailable: "

// The failures of a login read. Each says what is missing and nothing the
// program printed.
var (
	ErrNoGH = errors.New(credentialUnavailable +
		"the GitHub CLI (gh) is in none of the places Irrlicht looks for it")
	// gh answers a login it does not have and one it could not read from the
	// Keychain alike, so the message names both.
	ErrNoLogin = errors.New(credentialUnavailable +
		"the GitHub CLI gave no login for github.com: it has none, or it was not allowed to read it from the " +
		"macOS Keychain; after `gh auth login`, or to be asked again, turn this permission off and on again")
	ErrNoAnswer = errors.New(credentialUnavailable +
		"the GitHub CLI did not answer in time; to try again, turn this permission off and on again")
	ErrNotAToken = errors.New(credentialUnavailable +
		"the GitHub CLI printed something that is not a token")
)

// loginTimeout bounds one run of gh. gh may keep its token in the macOS
// Keychain, where a locked keychain asks the user first, so this is the time a
// person gets to answer: the same 15 s as Muse's Keychain read
// (museaccountapi's keychainTimeout). It is not a measurement of gh.
const loginTimeout = 15 * time.Second

// maxTokenBytes bounds what is kept of gh's output. GitHub's tokens are far
// shorter; a longer answer is not a token.
const maxTokenBytes = 1024

// loginArgs asks gh for the login it stores for github.com, whatever other
// hosts it knows.
var loginArgs = []string{"auth", "token", "--hostname", "github.com"}

// tokenVariables are the variables gh, or the Copilot CLI, takes a token from
// before a stored login. gh does not get them, so its answer is the stored
// login, the one the permission text names, or a failure.
var tokenVariables = []string{"GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN"}

// quietVariables keep gh from doing anything else: no question, no version
// check, no telemetry (`gh help environment`, gh 2.97.0).
var quietVariables = []string{"GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GH_TELEMETRY=false"}

// InstalledGH is the absolute path of gh in pathutil's fixed list of
// directories. It never searches PATH: a program found there would be run, and
// its output sent to GitHub, on the word of whoever set PATH.
//
// Only the daemon's wiring may name this function, because a resolver that has
// it runs the real gh (TestInstalledGH_OnlyTheDaemonsWiringNamesIt).
func InstalledGH() (string, error) { return pathutil.Resolve("gh") }

// GHLogin reads the GitHub login the GitHub CLI stores, by running
// `gh auth token --hostname github.com`. It implements
// outbound.CredentialResolver. A GHLogin without Find finds nothing, so a test
// that forgets it does not run the real program.
type GHLogin struct {
	// Find returns gh's absolute path.
	Find func() (string, error)
	// Timeout replaces loginTimeout when it is set.
	Timeout time.Duration
}

// Resolve runs gh once. What gh writes to standard error is not collected, so
// no error and no log can repeat it.
func (l GHLogin) Resolve(ctx context.Context) (outbound.Credential, error) {
	if l.Find == nil {
		return outbound.Credential{}, ErrNoGH
	}
	gh, err := l.Find()
	if err != nil {
		return outbound.Credential{}, ErrNoGH
	}
	timeout := l.Timeout
	if timeout <= 0 {
		timeout = loginTimeout
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out := &shellout.CappedBuffer{Limit: maxTokenBytes}
	cmd := exec.CommandContext(bounded, gh, loginArgs...)
	cmd.Env = loginEnvironment(os.Environ())
	cmd.Stdout = out
	cmd.WaitDelay = shellout.WaitDelay
	if err := cmd.Run(); err != nil {
		if shellout.Answered(err) {
			return outbound.Credential{}, ErrNoLogin
		}
		return outbound.Credential{}, ErrNoAnswer
	}
	token := strings.TrimSpace(out.String())
	if out.Overflowed() || !isToken(token) {
		return outbound.Credential{}, ErrNotAToken
	}
	return outbound.NewCredential(token), nil
}

// KeepFailure reports whether a failed read stays failed until the permission
// is granted again (services.NewGrantCredentialCache). Every failure after gh
// was started does: gh may have asked the Keychain, and a retry on the poll's
// own schedule would ask the user again and again. A missing gh asked nobody.
func KeepFailure(err error) bool { return !errors.Is(err, ErrNoGH) }

// loginEnvironment is env without the token variables, plus quietVariables.
func loginEnvironment(env []string) []string {
	kept := slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(tokenVariables, name)
	})
	return append(kept, quietVariables...)
}

// isToken reports whether s can be sent as one header value: printable ASCII
// with no space in it.
func isToken(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
}

// Package access models what an agent's tool calls touched: files, hosts,
// databases and secrets, each named and never with its content (#2375).
package access

import (
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Area is the kind of thing a target is.
type Area string

const (
	File     Area = "file" // a folder counts as one
	Network  Area = "network"
	Database Area = "database"
	Secret   Area = "secret"
)

// Areas are all of them, in the order of the document.
func Areas() []Area { return []Area{File, Network, Database, Secret} }

// Use is what a call did, or asked to do, with a target.
type Use string

const (
	Read  Use = "read"
	Write Use = "written" // also created, moved or deleted
	Reach Use = "reached" // a host or database, where read and written cannot be told apart
)

// Source says how good an entry is.
type Source string

const (
	// FromToolCall: the agent's own file or web tool named the target.
	FromToolCall Source = "tool_call"
	// FromCommand: worked out from a shell command. It shows what was asked for,
	// not what was really read.
	FromCommand Source = "from_command"
)

// Target is one thing a call names. Name is a file path, a host name, a database
// name or the name of a secret, and empty when names may not be kept.
type Target struct {
	Area   Area   `json:"area"`
	Name   string `json:"name,omitempty"`
	Use    Use    `json:"use"`
	Source Source `json:"source"`
}

// Call is one tool call as its transcript shows it.
type Call struct {
	ID      string    `json:"id,omitempty"`
	Tool    string    `json:"tool"`
	At      time.Time `json:"at"`
	Targets []Target  `json:"targets,omitempty"`
	// Unknown is set when the call touched, or may have touched, something that
	// is not in Targets.
	Unknown bool `json:"unknown,omitempty"`
}

// Decision is the end of a call. Known is false where the transcript does not
// say whether the call was allowed.
type Decision struct {
	ID      string
	Known   bool
	Refused bool
}

// Pass is what one read of a transcript showed.
type Pass struct {
	// FromStart: the read began at the transcript's first line, so it shows every
	// call the transcript has, those of earlier passes included.
	FromStart bool
	// File is the transcript's name without its folder.
	File string
	// Start is the time of the transcript's first event, zero when unknown.
	Start     time.Time
	Calls     []Call
	Decisions []Decision
}

// WithoutNames returns p without the name of any target. p stays as it is.
func (p *Pass) WithoutNames() *Pass {
	if p == nil {
		return nil
	}
	out := *p
	out.Calls = make([]Call, len(p.Calls))
	for i, c := range p.Calls {
		out.Calls[i] = c.withoutNames()
	}
	return &out
}

func (c Call) withoutNames() Call {
	targets := make([]Target, len(c.Targets))
	for i, t := range c.Targets {
		t.Name = ""
		targets[i] = t
	}
	c.Targets = targets
	return c
}

// add puts t on the call once, or marks the call when t has no usable name.
func (c *Call) add(t Target) {
	if t.Name == "" {
		c.Unknown = true
		return
	}
	for _, have := range c.Targets {
		if have == t {
			return
		}
	}
	c.Targets = append(c.Targets, t)
}

// AddFile puts a file the tool named on the call. dir is the directory a
// relative path starts from.
func (c *Call) AddFile(name, dir string, use Use) {
	c.add(Target{File, FilePath(name, dir), use, FromToolCall})
}

// AddURL puts the host of a URL the tool named on the call.
func (c *Call) AddURL(raw string) {
	c.add(Target{Network, HostOf(raw), Reach, FromToolCall})
}

// maxName is the longest name that is kept. A longer one is no path or host.
const maxName = 1024

func usable(name string) bool {
	return name != "" && len(name) <= maxName && !strings.ContainsFunc(name, func(r rune) bool {
		return r == unicode.ReplacementChar || unicode.IsControl(r)
	})
}

// FilePath is name as a clean absolute path, or "" when it cannot be told which
// file it is.
func FilePath(name, dir string) string {
	if !path.IsAbs(name) {
		if !path.IsAbs(dir) || name == "" {
			return ""
		}
		name = path.Join(dir, name)
	}
	if !usable(name) {
		return ""
	}
	return path.Clean(name)
}

var hostName = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_.-]*[a-z0-9_])?$|^[0-9a-f:.]*:[0-9a-f:.]*$`)

// HostOf is the host name of a URL and nothing else of it, or "" when it names
// none. A URL without a scheme is taken as curl takes it.
func HostOf(raw string) string {
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return cleanHost(u.Hostname())
}

func cleanHost(h string) string {
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if len(h) > 253 || !hostName.MatchString(h) {
		return ""
	}
	return h
}

var toolName = regexp.MustCompile(`^[A-Za-z0-9_.:/-]{1,128}$`)

// ToolName is name when it looks like the name of a tool, else "other": an agent
// can ask for a tool that does not exist, by any text.
func ToolName(name string) string {
	if toolName.MatchString(name) {
		return name
	}
	return "other"
}

package access

import (
	"regexp"
	"strings"
)

// word is one word of a shell command.
type word struct {
	text string
	// open: the shell puts something in here that the text does not show, such as
	// a variable or the files a wildcard matches.
	open bool
	// loose: what the shell puts in may make more than one word of it, or an
	// option, so that the words after it may mean something else.
	loose bool
	// hidden: a part of it is missing in text. before is the part up to there.
	hidden bool
	before string
	// named: a variable with a name is in it, so it may show a secret.
	named bool
	// quoted: a part of it was in quotes, so it is no keyword and no operator.
	quoted bool
}

// redirect is one redirection of a simple command.
type redirect struct {
	op     string // "<", ">", ">>", ">|", "&>", "<>", "<<"
	target word
}

// simple is one simple command: its words, and how it ends.
type simple struct {
	words     []word
	redirects []redirect
	heredoc   string // the text given to it with <<
	end       string // "", "&&", "||", ";", "|", "&"
	piped     bool   // it reads from the command before it
}

// readShell splits a command line into its simple commands. ok is false when a
// construct it does not know begins: what it returns up to there is certain, and
// nothing is said about the rest. A command whose quotes do not close returns
// nothing, because then every word may be wrong. home, when known, is what $HOME
// stands for.
func readShell(src, home string) (cmds []simple, ok bool) {
	l := &lexer{src: src}
	if !strings.ContainsAny(home, " \t\n*?[") {
		l.home = home // the shell would split or expand any other
	}
	for l.next() {
	}
	if l.broken {
		return nil, false
	}
	return l.cmds, !l.stopped
}

type lexer struct {
	src     string
	home    string
	pos     int
	cur     simple
	cmds    []simple
	pending []heredoc // whose text starts on the next line
	stopped bool      // an unknown construct began
	broken  bool      // the quoting does not add up
}

type heredoc struct {
	end    string // the line that ends it
	quoted bool   // the shell leaves the text as it is
	tabs   bool   // <<-
	cmd    int    // index in cmds
}

const shellBlank = " \t"

func (l *lexer) peek(s string) bool { return strings.HasPrefix(l.src[l.pos:], s) }

// next reads one word or operator. It reports whether there is more to read.
func (l *lexer) next() bool {
	for l.pos < len(l.src) && strings.IndexByte(shellBlank, l.src[l.pos]) >= 0 {
		l.pos++
	}
	if l.pos >= len(l.src) {
		if len(l.pending) > 0 {
			l.broken = true // a here-document without its text
		}
		l.finish("")
		return false
	}
	switch c := l.src[l.pos]; {
	case l.peek("\\\n"):
		l.pos += 2
	case c == '#':
		if i := strings.IndexByte(l.src[l.pos:], '\n'); i >= 0 {
			l.pos += i
		} else {
			l.pos = len(l.src)
		}
	case c == '\n':
		l.pos++
		l.finish(";")
		l.readHeredocs()
	case l.peek("&&"), l.peek("||"):
		l.operator(2)
	case l.peek("|&"), l.peek(";;"), c == '(', c == ')', l.peek("<("), l.peek(">("):
		l.stopped = true
	case l.peek("&>"), c == '<', c == '>':
		l.redirect()
	case c == '|', c == ';', c == '&':
		l.operator(1)
	default:
		l.word()
	}
	return !l.stopped && !l.broken
}

func (l *lexer) operator(n int) {
	op := l.src[l.pos : l.pos+n]
	l.pos += n
	if len(l.cur.words) == 0 && len(l.cur.redirects) == 0 {
		l.stopped = true // "; ;" or a leading "|" is no command line
		return
	}
	l.finish(op)
}

func (l *lexer) finish(end string) {
	if len(l.cur.words) == 0 && len(l.cur.redirects) == 0 {
		return
	}
	l.cur.end = end
	l.cmds = append(l.cmds, l.cur)
	l.cur = simple{piped: end == "|"}
}

// redirect reads a redirection.
func (l *lexer) redirect() {
	var op string
	for _, o := range []string{"<<<", "<<-", "<<", "<>", "<&", "<", "&>>", "&>", ">>", ">|", ">&", ">"} {
		if l.peek(o) {
			op = o
			break
		}
	}
	l.pos += len(op)
	for l.pos < len(l.src) && strings.IndexByte(shellBlank, l.src[l.pos]) >= 0 {
		l.pos++
	}
	before := len(l.cur.words)
	l.word()
	if l.stopped || l.broken {
		return
	}
	if len(l.cur.words) != before+1 {
		l.stopped = true
		return
	}
	target := l.cur.words[before]
	l.cur.words = l.cur.words[:before]
	switch op {
	case "<<", "<<-":
		if target.open { // the shell takes the word as it stands, and here a part of it is missing
			l.stopped = true
			return
		}
		l.pending = append(l.pending, heredoc{end: target.text, quoted: target.quoted, tabs: op == "<<-", cmd: len(l.cmds)})
		l.cur.redirects = append(l.cur.redirects, redirect{op: "<<"})
	case "<<<": // the text itself is the input
		l.cur.redirects = append(l.cur.redirects, redirect{op: "<<", target: target})
	case ">&", "<&":
		if target.text == "-" || !target.open && strings.Trim(target.text, "0123456789") == "" {
			return // another number, no file
		}
		l.cur.redirects = append(l.cur.redirects, redirect{op: ">", target: target})
	default:
		l.cur.redirects = append(l.cur.redirects, redirect{op: op, target: target})
	}
}

var (
	// expands finds a variable in the text of a here-document. "$?" and the like
	// show no more than a number.
	expands = regexp.MustCompile(`\$[\w{@*]`)
	escapes = strings.NewReplacer(`\\`, "", `\$`, "")
)

// readHeredocs takes the texts of the here-documents of the line that just ended.
func (l *lexer) readHeredocs() {
	for _, h := range l.pending {
		var body strings.Builder
		for {
			if l.pos >= len(l.src) {
				l.broken = true
				return
			}
			line, rest, more := strings.Cut(l.src[l.pos:], "\n")
			l.pos = len(l.src) - len(rest)
			if h.tabs {
				line = strings.TrimLeft(line, "\t")
			}
			if line == h.end {
				break
			}
			if !more {
				l.broken = true
				return
			}
			if !h.quoted && strings.HasSuffix(line, `\`) {
				l.stopped = true // the next line belongs to this one, so it may not be the end
				return
			}
			body.WriteString(line + "\n")
		}
		text := body.String()
		if !h.quoted && strings.ContainsAny(text, "`") || !h.quoted && strings.Contains(text, "$(") {
			l.stopped = true // it runs commands of its own
		}
		if h.cmd < len(l.cmds) {
			c := &l.cmds[h.cmd]
			c.heredoc = text
			if !h.quoted && expands.MatchString(escapes.Replace(text)) {
				c.redirects = append(c.redirects, redirect{op: "<<", target: word{named: true}})
			}
		}
	}
	l.pending = nil
}

// word reads one word onto the current command. A number right before a
// redirection is part of that redirection and not kept.
func (l *lexer) word() {
	var b strings.Builder
	w := word{}
	start := l.pos
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		switch {
		case c == '\'':
			i := strings.IndexByte(l.src[l.pos+1:], '\'')
			if i < 0 {
				l.broken = true
				return
			}
			b.WriteString(l.src[l.pos+1 : l.pos+1+i])
			l.pos += i + 2
			w.quoted = true
		case c == '"':
			if !l.doubleQuoted(&b, &w) {
				return
			}
		case c == '\\':
			if l.pos+1 >= len(l.src) {
				l.broken = true
				return
			}
			if l.src[l.pos+1] != '\n' {
				b.WriteByte(l.src[l.pos+1])
				w.quoted = true
			}
			l.pos += 2
		case c == '$' || c == '`':
			if !l.expansion(&b, &w) {
				return
			}
			w.loose = w.loose || w.hidden // it is split where it has a blank
		case c == '<' || c == '>':
			if l.pos > start && strings.Trim(l.src[start:l.pos], "0123456789") == "" {
				return // "2>file": the number belongs to the redirection
			}
			l.keep(b.String(), w)
			return
		case strings.IndexByte(" \t\n|&;()", c) >= 0:
			l.keep(b.String(), w)
			return
		default:
			if strings.IndexByte("*?[{", c) >= 0 || c == '~' && (l.pos > start || !l.homePrefix()) {
				w.open = true
				// No file is called like a URL, so the shell leaves that as it is.
				if c != '?' && c != '*' && c != '[' || urlHost.FindString(b.String()+string(c)) == "" {
					w.loose = true
				}
			}
			b.WriteByte(c)
			l.pos++
		}
	}
	l.keep(b.String(), w)
}

func (l *lexer) keep(text string, w word) {
	w.text = text
	l.cur.words = append(l.cur.words, w)
}

// homePrefix reports whether the "~" here stands for the user's own home.
func (l *lexer) homePrefix() bool {
	return l.pos+1 == len(l.src) || strings.IndexByte("/ \t\n|&;)<>", l.src[l.pos+1]) >= 0
}

// doubleQuoted reads a "…" part. It reports whether it closed.
func (l *lexer) doubleQuoted(b *strings.Builder, w *word) bool {
	w.quoted = true
	l.pos++
	for l.pos < len(l.src) {
		switch c := l.src[l.pos]; c {
		case '"':
			l.pos++
			return true
		case '\\':
			if l.pos+1 < len(l.src) && strings.IndexByte("$`\"\\\n", l.src[l.pos+1]) >= 0 {
				if l.src[l.pos+1] != '\n' {
					b.WriteByte(l.src[l.pos+1])
				}
				l.pos += 2
				continue
			}
			b.WriteByte(c)
			l.pos++
		case '$', '`':
			if !l.expansion(b, w) {
				return false
			}
		default:
			b.WriteByte(c)
			l.pos++
		}
	}
	l.broken = true
	return false
}

// expansion reads a "$…" of the kinds whose end is certain, a name or a single
// sign, and marks the word open. Any other one stops the reading.
func (l *lexer) expansion(b *strings.Builder, w *word) bool {
	rest := l.src[l.pos:]
	if rest[0] == '`' || strings.HasPrefix(rest, "$(") || strings.HasPrefix(rest, "$'") || strings.HasPrefix(rest, "$\"") || strings.HasPrefix(rest, "$[") {
		l.stopped = true
		return false
	}
	if strings.HasPrefix(rest, "${") {
		i := strings.IndexByte(rest, '}')
		if i < 0 || strings.Trim(rest[2:i], nameChars) != "" {
			l.stopped = true
			return false
		}
		l.variable(rest[2:i], b, w)
		l.pos += i + 1
		return true
	}
	n := 1
	for n < len(rest) && strings.IndexByte(nameChars, rest[n]) >= 0 {
		n++
	}
	switch {
	case n > 1:
		l.variable(rest[1:n], b, w)
	case len(rest) > 1 && strings.IndexByte("?$!#@*-", rest[1]) >= 0:
		w.hide(b.String())
		w.loose = w.loose || rest[1] == '@'
		n = 2
	default:
		b.WriteByte('$') // a "$" alone is itself
	}
	l.pos += n
	return true
}

func (l *lexer) variable(name string, b *strings.Builder, w *word) {
	if name == "HOME" && l.home != "" {
		b.WriteString(l.home)
		w.quoted = true
		return
	}
	w.hide(b.String())
	w.named = true
}

// hide marks that something the text does not show comes after before.
func (w *word) hide(before string) {
	if !w.hidden {
		w.before = before
	}
	w.open, w.hidden = true, true
	if w.before == "" || w.before[0] == '-' {
		w.loose = true
	}
}

// urlHost is a URL up to the sign after its host.
var urlHost = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://[^/?#\\\s]+[/?#]`)

// certain returns w with a text that is no name of anything, except for a URL's
// host when that comes before what is hidden.
func (w word) certain() word {
	if w.text = urlHost.FindString(w.before); w.text == "" {
		w.text = "\x00"
	}
	return w
}

const nameChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_"

package access

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// AddCommand puts on the call what a shell command names. dir is the directory it
// starts in and home the user's own, either "" when not known. A part that cannot
// be read with confidence marks the call unknown and is never guessed: a variable,
// a wildcard, a loop, or a program or option that is not in the table below.
func (c *Call) AddCommand(command, dir, home string) {
	r := &reading{call: c, dir: dir, home: home}
	r.script(command)
}

// reading is the state of one command line while it is read.
type reading struct {
	call     *Call
	dir      string // "" while it cannot be told
	moved    bool   // dir comes from a "cd" that holds only if that worked
	compound bool   // a loop, a condition or a function has begun
	home     string
	depth    int // of scripts given to another shell
}

func (r *reading) script(src string) {
	if strings.Contains(src, "HOME=") {
		r.home = "" // it may be another one from there on
	}
	cmds, ok := readShell(src, r.home)
	if !ok {
		r.call.Unknown = true
	}
	for i, cmd := range cmds {
		// A directory change holds for what follows only when it is known to have
		// happened in this shell.
		own := !cmd.piped && cmd.end != "|" && cmd.end != "&" && cmd.end != "||" && (i == 0 || cmds[i-1].end != "||")
		r.simple(cmd, own)
		if r.moved && cmd.end != "&&" && cmd.end != "|" {
			r.lost() // only "&&" shows that the "cd" before it worked
		}
	}
}

// lost is for when the directory cannot be told any more.
func (r *reading) lost() { r.dir, r.moved = "", false }

// fail marks the call: something in it could not be read.
func (r *reading) fail() { r.call.Unknown = true }

func (r *reading) simple(cmd simple, ownShell bool) {
	for _, re := range cmd.redirects {
		switch re.op {
		case "<<":
			if re.target.named {
				r.fail() // as "echo $KEY" below
			}
		case "<":
			r.file(re.target, Read)
		case "<>":
			r.file(re.target, Read)
			r.file(re.target, Write)
		default:
			r.file(re.target, Write)
		}
	}
	words := r.withoutPrefixes(cmd.words)
	if len(words) == 0 {
		return
	}
	if words[0].open {
		r.fail()
		r.lost()
		return
	}
	name := programName(words[0].text)
	args := words[1:]
	switch name {
	case "cd":
		// Behind "env" and the like it is another program, which moves only itself.
		r.changeDir(args, ownShell && !r.compound && len(words) == len(cmd.words))
		return
	case "sh", "bash", "zsh":
		r.shell(args)
		return
	case "apply_patch":
		r.patch(args, cmd.heredoc)
		return
	}
	p, known := programs[name]
	if !known {
		r.fail()
		r.compound = r.compound || keywords[name]
		if slices.ContainsFunc(words, func(w word) bool { return w.text == "cd" || changesShell[w.text] }) {
			r.lost()
		}
		return
	}
	if p.nothing {
		if slices.ContainsFunc(args, func(w word) bool { return w.open && !harmless(w) }) {
			r.fail() // "echo $KEY" shows something that is not in the command
		}
		return
	}
	if slices.ContainsFunc(args, func(w word) bool { return w.loose }) {
		r.fail()
		return
	}
	args = slices.Clone(args)
	for i, w := range args {
		if w.hidden {
			r.fail()
			args[i] = w.certain()
		}
	}
	a, ok := p.parse(args)
	if !ok {
		r.fail()
		return
	}
	a.piped = cmd.piped || slices.ContainsFunc(cmd.redirects, func(re redirect) bool { return re.op == "<" || re.op == "<<" })
	p.touches(r, a)
}

// changesShell are commands that can move the shell to another directory, or run
// text from elsewhere in it.
var changesShell = map[string]bool{"pushd": true, "popd": true, "eval": true, "source": true, ".": true, "builtin": true}

// keywords begin something that may run never, later or more than once.
var keywords = map[string]bool{
	"if": true, "then": true, "elif": true, "else": true, "for": true, "while": true, "until": true, "do": true,
	"case": true, "select": true, "function": true, "{": true, "!": true,
}

// harmless reports whether an open word shows no more than a number: "$?" and the
// like leave no text behind.
func harmless(w word) bool { return !strings.ContainsAny(w.text, "*?[{~") && !w.named }

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// withoutPrefixes removes what may stand before a program: assignments, and the
// programs that only run another one. A value is never kept.
func (r *reading) withoutPrefixes(words []word) []word {
	for len(words) > 0 {
		w := words[0]
		switch {
		case assignment.MatchString(w.text):
			words = words[1:]
		case w.open || w.quoted:
			return words
		case slices.Contains([]string{"command", "nohup", "time", "env", "sudo", "exec"}, w.text) &&
			len(words) > 1 && !strings.HasPrefix(words[1].text, "-"):
			words = words[1:]
		case w.text == "timeout" && len(words) > 2 && !words[1].open && duration.MatchString(words[1].text):
			words = words[2:]
		default:
			return words
		}
	}
	return nil
}

var duration = regexp.MustCompile(`^[0-9.]+[smhd]?$`)

// programName is the name of a program from the system's own folders. A program
// at another path may be anything, whatever it is called.
func programName(text string) string {
	dir, name := path.Split(text)
	switch dir {
	case "", "/bin/", "/usr/bin/", "/usr/local/bin/", "/opt/homebrew/bin/":
		return name
	}
	return text
}

func (r *reading) changeDir(args []word, ownShell bool) {
	to := word{text: "~"}
	if len(args) > 0 {
		to = args[0]
	}
	dir := ""
	if len(args) < 2 && to.text != "-" && ownShell {
		dir = r.path(to)
	}
	switch dir {
	case r.dir: // the same one, whether it worked or not
	case "":
		r.fail()
		r.lost()
	default:
		r.dir, r.moved = dir, true
	}
}

// shell reads the script of `bash -c "…"`.
func (r *reading) shell(args []word) {
	if len(args) == 2 && !args[0].open && !args[1].open && r.depth < 3 &&
		(args[0].text == "-c" || args[0].text == "-lc" || args[0].text == "-ec") {
		inner := &reading{call: r.call, dir: r.dir, home: r.home, depth: r.depth + 1}
		inner.script(args[1].text)
		return
	}
	r.fail()
}

func (r *reading) patch(args []word, heredoc string) {
	switch {
	case len(args) == 0 && heredoc != "":
		r.call.addPatch(heredoc, r.dir, FromCommand)
	case len(args) == 1 && !args[0].open:
		r.call.addPatch(args[0].text, r.dir, FromCommand)
	default:
		r.fail()
	}
}

// notInNames are signs that scripts, queries, patterns and URLs have and file
// names seldom. A word with one of them is not taken for a file, in case a
// program reads its words in a way that is not known here.
const notInNames = "|<>=?;&^\"'`$*{}\\"

// path is the file a word names, or "".
func (r *reading) path(w word) string {
	text := w.text
	if w.open || strings.ContainsAny(text, notInNames) || strings.HasPrefix(text, "+") {
		return ""
	}
	if !w.quoted && (text == "~" || strings.HasPrefix(text, "~/")) {
		if r.home == "" {
			return ""
		}
		text = r.home + text[1:]
	}
	return FilePath(text, r.dir)
}

// file puts the file a word names on the call. The devices are no files.
func (r *reading) file(w word, use Use) {
	if !w.open && (strings.HasPrefix(w.text, "/dev/std") || strings.HasPrefix(w.text, "/dev/fd/") || w.text == "/dev/null" || w.text == "/dev/tty") {
		return
	}
	r.add(File, r.path(w), use)
}

func (r *reading) files(words []word, use Use) {
	for _, w := range words {
		if w.text == "-" && use == Read {
			continue // what is piped to it
		}
		r.file(w, use)
	}
}

func (r *reading) here(use Use) { r.add(File, FilePath(".", r.dir), use) }

func (r *reading) add(area Area, name string, use Use) {
	if !usable(name) {
		name = ""
	}
	r.call.add(Target{area, name, use, FromCommand})
}

// AddPatch puts the files of a patch in the form of Codex's apply_patch on the
// call.
func (c *Call) AddPatch(patch, dir string) { c.addPatch(patch, dir, FromToolCall) }

func (c *Call) addPatch(patch, dir string, source Source) {
	before := len(c.Targets)
	for line := range strings.Lines(patch) {
		line = strings.TrimRight(line, "\r\n")
		for _, head := range []string{"*** Add File: ", "*** Update File: ", "*** Delete File: ", "*** Move to: "} {
			if name, ok := strings.CutPrefix(line, head); ok {
				c.add(Target{File, FilePath(strings.TrimSpace(name), dir), Write, source})
			}
		}
	}
	if len(c.Targets) == before {
		c.Unknown = true
	}
}

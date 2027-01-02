package access

import (
	"net/url"
	"regexp"
	"strings"
)

// Each function here says what one program, or a group of them, touches with the
// words it was given.

func readAll(r *reading, a args)  { r.files(a.operands, Read) }
func writeAll(r *reading, a args) { r.files(a.operands, Write) }

func readAllOrHere(r *reading, a args) {
	r.files(a.operands, Read)
	if len(a.operands) == 0 {
		r.here(Read)
	}
}

// readTwo is for programs that take numbers behind two files.
func readTwo(r *reading, a args) {
	if len(a.operands) != 2 {
		r.fail()
		return
	}
	readAll(r, a)
}

// nothingWithWords is for commands that show every variable when they get no word.
func nothingWithWords(r *reading, a args) {
	if len(a.operands) == 0 || a.operands[0].text == "-p" {
		r.fail()
	}
}

// showDate: with -r or -f the date can come out of a file.
func showDate(r *reading, a args) {
	for _, w := range a.operands {
		if strings.HasPrefix(w.text, "-") && strings.ContainsAny(w.text, "rf") {
			r.fail()
		}
	}
}

// changeMode: the access lists of macOS are a mode of two words, "+a 'me allow read'".
func changeMode(r *reading, a args) {
	if len(a.operands) > 0 && strings.HasPrefix(a.operands[0].text, "+a") {
		r.fail()
		return
	}
	writeAllButFirst(r, a)
}

// writeAllButFirst is for programs whose first operand is a mode or an owner.
func writeAllButFirst(r *reading, a args) {
	if len(a.operands) < 2 {
		r.fail()
		return
	}
	r.files(a.operands[1:], Write)
}

func readFirstWriteSecond(r *reading, a args) {
	first := min(1, len(a.operands))
	r.files(a.operands[:first], Read)
	r.files(a.operands[first:], Write)
}

func sortFiles(r *reading, a args) {
	readAll(r, a)
	r.files(a.values("-o"), Write)
}

func copyFiles(r *reading, a args) { r.sourcesAndTarget(a.operands, Read) }
func moveFiles(r *reading, a args) { r.sourcesAndTarget(a.operands, Write) }

func (r *reading) sourcesAndTarget(words []word, use Use) {
	if len(words) < 2 {
		r.fail()
		return
	}
	last := len(words) - 1
	r.files(words[:last], use)
	r.files(words[last:], Write)
}

// makeLink touches the link only. What a symbolic link points to is not opened,
// and its text does not start from the current directory.
func makeLink(r *reading, a args) {
	if len(a.operands) != 2 {
		r.fail()
		return
	}
	r.files(a.operands[1:], Write)
}

// findTests are the tests of find that only choose by name, kind, age or size,
// with the number of values that follow. Any other can run a program or delete.
var findTests = map[string]int{
	"-name": 1, "-iname": 1, "-path": 1, "-ipath": 1, "-type": 1, "-maxdepth": 1, "-mindepth": 1, "-mtime": 1,
	"-mmin": 1, "-size": 1, "-perm": 1, "-user": 1, "-print": 0, "-print0": 0, "-not": 0, "!": 0, "-o": 0, "-a": 0,
	"-or": 0, "-and": 0, "-prune": 0, "(": 0, ")": 0, "-empty": 0,
}

func findFiles(r *reading, a args) {
	words := a.operands
	n := 0
	for n < len(words) && !strings.HasPrefix(words[n].text, "-") && words[n].text != "!" && words[n].text != "(" {
		n++
	}
	if n == 0 {
		r.fail() // where it starts differs between systems
	}
	r.files(words[:n], Read)
	for i := n; i < len(words); i++ {
		values, ok := findTests[words[i].text]
		if !ok {
			r.fail()
			return
		}
		i += values
	}
}

var grepProgram = program{
	flags: "nilcvwEFPrRHhoqsxaILzU", valued: "efmABC",
	long: "--recursive --ignore-case --line-number --files-with-matches --count --invert-match --word-regexp " +
		"--extended-regexp --fixed-strings --no-filename --with-filename --only-matching --quiet --text --color --colour",
	longValued: "--include --exclude --exclude-dir --max-count --context --after-context --before-context --regexp --file",
	touches: func(r *reading, a args) {
		r.search(a, a.has("-r", "-R", "--recursive"))
	},
}

var ripgrep = program{
	flags: "nilcvwSFuNHosxUP", valued: "egtTABCmfMrj",
	long: "--files --hidden --no-ignore --no-heading --line-number --ignore-case --files-with-matches --count " +
		"--fixed-strings --multiline --json --no-messages --word-regexp --pcre2 --no-filename --with-filename --stats",
	longValued: "--glob --iglob --type --type-not --max-count --context --after-context --before-context --regexp --file " +
		"--replace --sort --color --max-depth",
	touches: func(r *reading, a args) {
		r.search(a, !a.piped || a.has("--files"))
	},
}

// search is grep's command line: the first operand is the pattern, unless it was
// given by an option. hereByDefault: without a file it searches this directory.
func (r *reading) search(a args, hereByDefault bool) {
	files := a.operands
	if !a.has("-e", "--regexp", "-f", "--file", "--files") {
		if len(files) == 0 {
			r.fail()
			return
		}
		files = files[1:]
	}
	r.files(a.values("-f", "--file"), Read)
	r.files(files, Read)
	if len(files) == 0 && hereByDefault {
		r.here(Read)
	}
}

func editLines(r *reading, a args) {
	scripts, files := a.values("-e", "--expression"), a.operands
	fromFile := a.values("-f", "--file")
	if a.bare("-i") {
		// On macOS this word is the suffix of a copy, with GNU the script or a file.
		switch next := files[0].text; {
		case next == "":
			files = files[1:]
		case len(scripts)+len(fromFile) > 0:
			r.fail()
			files = files[1:]
		case sedSuffix.MatchString(next) && !plainSed(next):
			files = files[1:]
		}
	}
	if len(fromFile) > 0 {
		r.files(fromFile, Read)
		r.fail() // the script can name files of its own
	} else if len(scripts) == 0 {
		if len(files) == 0 {
			r.fail()
			return
		}
		scripts, files = files[:1], files[1:]
	}
	for _, s := range scripts {
		if !plainSed(s.text) {
			r.fail()
		}
	}
	use := Read
	if a.has("-i", "--in-place") {
		use = Write
	}
	r.files(files, use)
}

var (
	sedSuffix  = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
	sedLines   = regexp.MustCompile(`^[0-9,$;pdq= ]+$`)
	sedAddress = regexp.MustCompile(`^([0-9]+|\$|/[^/]*/)?(,([0-9]+|\$|/[^/]*/|\+[0-9]+))?`)
	sedFlags   = regexp.MustCompile(`^[gpIi0-9]*$`)
)

// plainSed reports whether a sed script is certain to name no file: lines that
// are printed or deleted, or one substitution.
func plainSed(script string) bool {
	if sedLines.MatchString(script) {
		return true
	}
	rest := script[len(sedAddress.FindString(script)):]
	if rest == "p" || rest == "d" || rest == "q" {
		return true
	}
	if len(rest) < 4 || rest[0] != 's' {
		return false
	}
	parts, escaped := []string{""}, false
	for _, c := range rest[2:] {
		if !escaped && string(c) == rest[1:2] {
			parts = append(parts, "")
			continue
		}
		escaped = !escaped && c == '\\'
		parts[len(parts)-1] += string(c)
	}
	return len(parts) == 3 && sedFlags.MatchString(parts[2])
}

func awkProgram(r *reading, a args) {
	files := a.operands
	if fromFile := a.values("-f"); len(fromFile) > 0 {
		r.files(fromFile, Read)
		r.fail()
	} else {
		if len(files) == 0 {
			r.fail()
			return
		}
		if strings.ContainsAny(files[0].text, ">|") || strings.Contains(files[0].text, "getline") || strings.Contains(files[0].text, "system") || strings.Contains(files[0].text, "ENVIRON") {
			r.fail() // it can read, write, run or show something
		}
		files = files[1:]
	}
	for _, f := range files {
		if !assignment.MatchString(f.text) {
			r.files([]word{f}, Read)
		}
	}
}

func jqFilter(r *reading, a args) {
	if len(a.operands) == 0 {
		r.fail()
		return
	}
	if f := a.operands[0].text; strings.Contains(f, "include") || strings.Contains(f, "import") || strings.Contains(f, "env") || strings.Contains(f, "ENV") {
		r.fail()
	}
	r.files(a.operands[1:], Read)
}

func (r *reading) host(name string) { r.add(Network, name, Reach) }

func (r *reading) hosts(words []word) {
	if len(words) == 0 {
		r.fail()
	}
	for _, w := range words {
		r.host(HostOf(w.text))
	}
}

func curlTransfer(r *reading, a args) {
	r.hosts(append(a.operands, a.values("--url")...))
	r.files(a.values("-T", "--upload-file"), Read)
	r.output(a.values("-o", "--output"))
	for _, v := range a.values("-d", "--data", "--data-binary", "--data-urlencode", "--json") {
		if name, ok := strings.CutPrefix(v.text, "@"); ok {
			r.files([]word{{text: name, open: v.open, quoted: true}}, Read)
		}
	}
	for _, v := range a.values("-F", "--form", "-H", "--header", "-w", "--write-out", "--data-urlencode") {
		if strings.HasPrefix(v.text, "@") || strings.Contains(v.text, "=@") || strings.Contains(v.text, "=<") {
			r.fail()
		}
	}
	for _, v := range a.values("--data-urlencode") {
		if i := strings.IndexAny(v.text, "=@"); i > 0 && v.text[i] == '@' {
			r.fail() // "name@file"
		}
	}
	if a.has("-O", "-J", "--remote-name") {
		r.fail() // the file is named after the URL, which is not kept
	}
}

// output is the file of an option like -o. "-" is the program's own output.
func (r *reading) output(words []word) {
	for _, w := range words {
		if w.text != "-" {
			r.file(w, Write)
		}
	}
}

func wgetTransfer(r *reading, a args) {
	r.hosts(a.operands)
	out := a.values("-O", "--output-document")
	r.output(out)
	if len(out) == 0 && !a.has("--spider") {
		r.fail() // the file is named after the URL
	}
}

// remoteHost is the host of "user@host:path" and of a URL. ok is false for a
// local path.
func remoteHost(text string) (host string, ok bool) {
	if strings.Contains(text, "://") {
		return HostOf(text), true
	}
	before, _, found := strings.Cut(text, ":")
	if !found || strings.Contains(before, "/") {
		return "", false
	}
	return cleanHost(before[strings.LastIndex(before, "@")+1:]), true
}

func sshHost(r *reading, a args) {
	if len(a.operands) == 0 {
		r.fail()
		return
	}
	target := a.operands[0].text
	if !strings.Contains(target, "://") {
		target += ":"
	}
	host, _ := remoteHost(target)
	r.host(host)
	r.fail() // what happens on the other machine is not seen
}

func secureCopy(r *reading, a args) {
	if len(a.operands) < 2 {
		r.fail()
		return
	}
	for i, w := range a.operands {
		use := Read
		if i == len(a.operands)-1 {
			use = Write
		}
		if host, remote := remoteHost(w.text); remote {
			r.host(host)
		} else {
			r.file(w, use)
		}
	}
}

var cloneOptions = program{
	flags: "qv", valued: "bo",
	long: "--quiet --single-branch --recursive --recurse-submodules --bare --no-tags", longValued: "--depth --branch",
}

// gitClone is the one command of git that names what it touches.
func gitClone(r *reading, a args) {
	if len(a.operands) == 0 || a.operands[0].text != "clone" {
		r.fail()
		return
	}
	c, ok := cloneOptions.parse(a.operands[1:])
	if !ok || len(c.operands) == 0 {
		r.fail()
		return
	}
	if host, remote := remoteHost(c.operands[0].text); remote {
		r.host(host)
	} else {
		r.file(c.operands[0], Read)
	}
	if len(c.operands) != 2 {
		r.fail() // the folder is named after the URL
		return
	}
	r.file(c.operands[1], Write)
}

func (r *reading) database(name string) { r.add(Database, name, Reach) }

// sqlWithFiles reports whether a query, or a command of the program among it, can
// name files.
func sqlWithFiles(words []word) bool {
	for _, w := range words {
		q := strings.ToLower(strings.TrimSpace(w.text))
		if strings.HasPrefix(q, ".") || strings.Contains(q, `\`) {
			return true
		}
		for _, s := range []string{"attach", "readfile", "writefile", "copy", "outfile", "infile", "load_extension", "source", "pg_read", "dblink"} {
			if strings.Contains(q, s) {
				return true
			}
		}
	}
	return false
}

func sqliteFile(r *reading, a args) {
	if len(a.operands) == 0 {
		r.fail()
		return
	}
	if name, file := sqliteName(a.operands[0]); file {
		r.database(r.path(name))
	}
	if a.piped || len(a.operands) == 1 || sqlWithFiles(a.operands[1:]) || sqlWithFiles(a.values("-cmd")) {
		r.fail()
	}
}

// sqliteName is the file in an SQLite URI, or w when it is none. file is false for
// a database in memory. What stands behind the "?" can be a key.
func sqliteName(w word) (name word, file bool) {
	if text, ok := strings.CutPrefix(w.text, "file:"); ok {
		query := ""
		if i := strings.IndexAny(text, "?#"); i >= 0 {
			text, query = text[:i], text[i:]
		}
		if strings.Contains(query, "mode=memory") {
			return w, false
		}
		if rest, ok := strings.CutPrefix(text, "//"); ok {
			text = strings.TrimPrefix(rest, "localhost")
			if !strings.HasPrefix(text, "/") {
				text = ""
			}
		}
		if strings.Contains(text, "%") {
			text = "" // a sign is written as its number
		}
		w.text, w.quoted = text, true
	}
	return w, w.text != ":memory:"
}

func psqlDatabase(r *reading, a args) {
	name := append(a.values("-d", "--dbname"), a.operands...)
	if len(name) == 0 || !r.databaseOf(name[0].text) {
		r.fail()
	}
	for _, h := range a.values("-h", "--host") {
		if !strings.HasPrefix(h.text, "/") {
			r.host(cleanHost(h.text))
		}
	}
	files := a.values("-f", "--file")
	r.files(files, Read)
	r.output(a.values("-o", "--output"))
	queries := a.values("-c", "--command")
	if len(files) > 0 || len(queries) == 0 || sqlWithFiles(queries) {
		r.fail()
	}
}

func mysqlDatabase(r *reading, a args) {
	// Who writes "-p secret" means a password, and mysql takes it for the database.
	name := append(a.values("-D", "--database"), a.operands...)
	if len(name) != 1 || a.bare("-p") || !r.databaseOf(name[0].text) {
		r.fail()
	}
	for _, h := range a.values("-h", "--host") {
		r.host(cleanHost(h.text))
	}
	queries := a.values("-e", "--execute")
	if len(queries) == 0 || sqlWithFiles(queries) {
		r.fail()
	}
}

var databaseName = regexp.MustCompile(`^[A-Za-z0-9_$.-]{1,128}$`)

// databaseOf puts a database on the call that is given by name or by URL. Of a
// URL only host and database are kept: it can hold a password. It reports whether
// the name was understood.
func (r *reading) databaseOf(text string) bool {
	if scheme, _, ok := strings.Cut(text, "://"); ok && (scheme == "postgres" || scheme == "postgresql" || scheme == "mysql") {
		u, err := url.Parse(text)
		if err != nil {
			return false
		}
		if h := u.Hostname(); h != "" {
			r.host(cleanHost(h))
		}
		text = strings.TrimPrefix(u.Path, "/")
	}
	if !databaseName.MatchString(text) {
		return false
	}
	r.database(text)
	return true
}

// secretName is how a store names a secret. A value seldom looks like that, but
// where a name is expected nothing else is accepted.
var secretName = regexp.MustCompile(`^[A-Za-z0-9_ ./:@-]{1,256}$`)

func (r *reading) secret(name string) {
	if !secretName.MatchString(name) {
		name = ""
	}
	r.add(Secret, name, Read)
}

func keychainItem(r *reading, a args) {
	names := append(a.values("-s"), a.values("-l")...)
	if len(a.operands) != 1 || len(names) == 0 || (a.operands[0].text != "find-generic-password" && a.operands[0].text != "find-internet-password") {
		r.fail()
		return
	}
	r.secret(names[0].text)
}

// startsWith reports whether the operands begin with the words of a subcommand.
func (a args) startsWith(words []string) bool {
	if len(a.operands) < len(words) {
		return false
	}
	for i, w := range words {
		if a.operands[i].text != w {
			return false
		}
	}
	return true
}

// wordsThenSecret is for "vault kv get NAME": a subcommand, then one name.
func wordsThenSecret(words ...string) func(*reading, args) {
	return func(r *reading, a args) {
		if !a.startsWith(words) || len(a.operands) != len(words)+1 {
			r.fail()
			return
		}
		r.secret(a.operands[len(words)].text)
	}
}

// optionSecret is for a subcommand that takes the name as an option. extra is how
// many other operands follow the subcommand.
func optionSecret(words []string, extra int, option string) func(*reading, args) {
	return func(r *reading, a args) {
		names := a.values(option)
		if !a.startsWith(words) || len(a.operands) != len(words)+extra || len(names) != 1 {
			r.fail()
			return
		}
		r.secret(names[0].text)
	}
}

func kubectlSecret(r *reading, a args) {
	if len(a.operands) == 2 {
		if name, ok := strings.CutPrefix(a.operands[1].text, "secret/"); ok && a.operands[0].text == "get" {
			r.secret(name)
			return
		}
	}
	if len(a.operands) != 3 || a.operands[0].text != "get" || (a.operands[1].text != "secret" && a.operands[1].text != "secrets") {
		r.fail()
		return
	}
	r.secret(a.operands[2].text)
}

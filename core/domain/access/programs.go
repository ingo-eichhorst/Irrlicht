package access

import (
	"regexp"
	"slices"
	"strings"
)

// program is what is known of a program's command line. Options are listed
// because one that is not listed could take the next word as its value, and then
// a pattern or a password would be read as a file name.
type program struct {
	nothing bool   // touches nothing but its own output
	raw     bool   // gets its words as operands, because its options follow rules of their own
	flags   string // one-letter options without a value
	valued  string // one-letter options with one
	// one-letter options whose value can only be attached. It is never kept.
	// Without one, the option has the next word as its value, see bare.
	attached string
	// long options without and with a value, each between blanks. They are also
	// the ones of programs that write long options with one dash.
	// A long option without one can have it after a "=", as in "--color=never".
	long, longValued string
	numbers          bool // takes "-5" and "+5"
	touches          func(r *reading, a args)
}

// args is a command line taken apart.
type args struct {
	opts     []opt
	operands []word
	piped    bool // something is given to the program on its input
}

type opt struct {
	name  string // "-o" or "--output"
	value word
	next  bool // value is the word behind the option, and may not belong to it
}

func (a args) has(names ...string) bool {
	return slices.ContainsFunc(a.opts, func(o opt) bool { return slices.Contains(names, o.name) })
}

func (a args) values(names ...string) []word {
	var out []word
	for _, o := range a.opts {
		if slices.Contains(names, o.name) {
			out = append(out, o.value)
		}
	}
	return out
}

// bare reports whether the first operand stands right behind the option name,
// which has no value: it may be meant as one.
func (a args) bare(name string) bool {
	return len(a.operands) > 0 && slices.ContainsFunc(a.opts, func(o opt) bool {
		return o.name == name && o.next && o.value == a.operands[0]
	})
}

func listed(list, name string) bool { return strings.Contains(" "+list+" ", " "+name+" ") }

var number = regexp.MustCompile(`^[-+][0-9]+$`)

// parse takes words apart. ok is false when one of them is an option that is not
// listed, or when a value is missing.
func (p program) parse(words []word) (a args, ok bool) {
	if p.raw {
		return args{operands: words}, true
	}
	for i := 0; i < len(words); i++ {
		text := words[i].text
		value := func(name string) bool {
			if i+1 >= len(words) {
				return false
			}
			i++
			a.opts = append(a.opts, opt{name: name, value: words[i]})
			return true
		}
		name, attached, equals := strings.Cut(text, "=")
		switch {
		case text == "--":
			a.operands = append(a.operands, words[i+1:]...)
			return a, true
		case p.numbers && number.MatchString(text), text == "", text[0] != '-', text == "-":
			if p.numbers && number.MatchString(text) {
				continue
			}
			a.operands = append(a.operands, words[i])
		case !equals && listed(p.long, text):
			a.opts = append(a.opts, opt{name: text})
		case equals && (listed(p.longValued, name) || listed(p.long, name)):
			a.opts = append(a.opts, opt{name: name, value: word{text: attached, quoted: words[i].quoted}})
		case !equals && listed(p.longValued, text):
			if !value(text) {
				return a, false
			}
		case strings.HasPrefix(text, "--"):
			return a, false
		default:
			next := word{}
			if i+1 < len(words) {
				next = words[i+1]
			}
			if !p.letters(text[1:], &a, value, words[i].quoted, next) {
				return a, false
			}
		}
	}
	return a, true
}

// letters reads "-nE" and "-ofile".
func (p program) letters(text string, a *args, value func(string) bool, quoted bool, next word) bool {
	for j := range len(text) {
		name := "-" + text[j:j+1]
		switch {
		case strings.Contains(p.flags, name[1:]):
			a.opts = append(a.opts, opt{name: name})
		case strings.Contains(p.valued, name[1:]):
			if j+1 == len(text) {
				return value(name)
			}
			a.opts = append(a.opts, opt{name: name, value: word{text: text[j+1:], quoted: quoted}})
			return true
		case strings.Contains(p.attached, name[1:]):
			o := opt{name: name}
			if j+1 == len(text) {
				o.value, o.next = next, true
			}
			a.opts = append(a.opts, o)
			return true
		default:
			return false
		}
	}
	return true
}

var nothing = program{nothing: true}

// programs is every program whose command line is read. Options are those of the
// macOS and the GNU version; where the two disagree about one it is left out.
var programs = map[string]program{
	"echo": nothing, "printf": nothing, "true": nothing, "false": nothing, ":": nothing, "pwd": nothing,
	"sleep": nothing, "whoami": nothing, "id": nothing, "uname": nothing, "hostname": nothing,
	"which": nothing, "type": nothing, "exit": nothing, "unset": nothing, "seq": nothing,
	"basename": nothing, "dirname": nothing, "wait": nothing, "kill": nothing, "pkill": nothing, "pgrep": nothing,
	"uptime": nothing, "clear": nothing, "ps": nothing, "disown": nothing, "jobs": nothing,
	"command": {flags: "vV", touches: func(r *reading, a args) {
		if !a.has("-v", "-V") {
			r.fail()
		}
	}},
	"export": {raw: true, touches: nothingWithWords}, "set": {raw: true, touches: nothingWithWords},
	"date": {raw: true, touches: showDate},

	"cat":       {flags: "benstuvAET", touches: readAll},
	"head":      {flags: "qv", valued: "nc", longValued: "--lines --bytes", numbers: true, touches: readAll},
	"tail":      {flags: "fFrqv", valued: "nc", longValued: "--lines --bytes", numbers: true, touches: readAll},
	"less":      {flags: "FRSXNi", touches: readAll},
	"wc":        {flags: "lwcmL", long: "--lines --words --bytes", touches: readAll},
	"nl":        {flags: "p", valued: "bnwsvi", touches: readAll},
	"tac":       {touches: readAll},
	"file":      {flags: "bLi", long: "--brief --mime-type", touches: readAll},
	"stat":      {flags: "xLq", valued: "c", longValued: "--format", touches: readAll},
	"md5":       {flags: "qr", touches: readAll},
	"md5sum":    {touches: readAll},
	"shasum":    {valued: "a", touches: readAll},
	"sha256sum": {touches: readAll},
	"xxd":       {flags: "pu", valued: "lsc", touches: readFirstWriteSecond},
	"strings":   {flags: "a", valued: "n", touches: readAll},
	"cmp":       {flags: "sl", touches: readTwo},
	"diff":      {flags: "uNrqwbBi", valued: "U", long: "--brief --recursive --unified", touches: readAll},
	"uniq":      {flags: "cdui", valued: "fs", touches: readFirstWriteSecond},
	"cut":       {flags: "sn", valued: "dfcb", touches: readAll},
	"column":    {flags: "t", valued: "sc", touches: readAll},
	"sort":      {flags: "nrufbghVRM", valued: "ktTo", long: "--unique --reverse --numeric-sort", touches: sortFiles},
	"ls":        {flags: "laAhtrR1dFSGinop@", long: "--all --human-readable --recursive", touches: readAllOrHere},
	"tree":      {flags: "adfhD", valued: "LIP", touches: readAllOrHere},
	"du":        {flags: "shackmg", valued: "d", longValued: "--max-depth", touches: readAllOrHere},
	"find":      {raw: true, touches: findFiles},
	"grep":      grepProgram,
	"egrep":     grepProgram,
	"fgrep":     grepProgram,
	"rg":        ripgrep,
	"sed":       {flags: "nErsu", valued: "ef", attached: "i", long: "--quiet --silent --regexp-extended --in-place", longValued: "--expression --file", touches: editLines},
	"awk":       {valued: "Fvf", touches: awkProgram},
	"jq":        {flags: "rcsneSMCja", long: "--raw-output --compact-output --slurp --null-input --exit-status --sort-keys", touches: jqFilter},

	"touch": {flags: "acm", touches: writeAll},
	"mkdir": {flags: "pv", valued: "m", long: "--parents", touches: writeAll},
	"rmdir": {flags: "pv", touches: writeAll},
	"rm":    {flags: "rRfdvi", long: "--recursive --force", touches: writeAll},
	"tee":   {flags: "ai", long: "--append", touches: writeAll},
	"chmod": {flags: "RvfhP", touches: changeMode},
	"chown": {flags: "RvfhP", touches: writeAllButFirst},
	"cp":    {flags: "rRapfinvLHPcX", long: "--recursive --archive", touches: copyFiles},
	"mv":    {flags: "finv", long: "--force", touches: moveFiles},
	"ln":    {flags: "sfnhv", long: "--symbolic --force", touches: makeLink},

	"curl": {
		flags: "sSfLkiIvgGN46#OJ", valued: "XHdoumAewTF",
		long:       "--silent --show-error --fail --fail-with-body --location --insecure --include --head --verbose --compressed --get --no-buffer --http1.1 --http2 --remote-name",
		longValued: "--request --header --data --data-raw --data-binary --data-urlencode --json --output --user --user-agent --referer --max-time --connect-timeout --retry --retry-delay --write-out --upload-file --form --url",
		touches:    curlTransfer,
	},
	"wget": {
		flags: "qvcSN", valued: "OUTt",
		long:       "--quiet --continue --no-check-certificate --spider --server-response",
		longValued: "--output-document --header --user-agent --timeout --tries --post-data --user --password --method --body-data",
		touches:    wgetTransfer,
	},
	"git":  {raw: true, touches: gitClone},
	"ssh":  {flags: "TtvNqAnfC46", valued: "pilFoLRDJ", touches: sshHost},
	"scp":  {flags: "rpqC", valued: "PiFo", touches: secureCopy},
	"ping": {flags: "qn", valued: "ctiW", touches: func(r *reading, a args) { r.hosts(a.operands) }},

	"sqlite3": {
		long:       "-header -noheader -csv -json -line -list -column -table -box -markdown -readonly -batch -bail -html -quote",
		longValued: "-separator -cmd -nullvalue", touches: sqliteFile,
	},
	"psql": {
		flags: "AtqXxw1", valued: "hpUdcfvPFRo",
		long:       "--tuples-only --no-align --quiet --no-psqlrc --expanded --no-password --single-transaction --csv",
		longValued: "--host --port --username --dbname --command --file --set --variable --pset --output",
		touches:    psqlDatabase,
	},
	"mysql": {
		flags: "BNstrv", valued: "hPuDe", attached: "p",
		long:       "--batch --skip-column-names --silent --table --raw",
		longValued: "--host --port --user --database --execute --password",
		touches:    mysqlDatabase,
	},

	"security": {flags: "wg", valued: "salDcjrt", touches: keychainItem},
	"op":       {flags: "n", long: "--no-newline", longValued: "--account", touches: wordsThenSecret("read")},
	"pass":     {touches: wordsThenSecret("show")},
	"vault": {
		longValued: "-field -format -version -mount -namespace -address", touches: wordsThenSecret("kv", "get"),
	},
	"kubectl": {
		valued: "no", longValued: "--namespace --output --context", touches: kubectlSecret,
	},
	"aws": {
		long:       "--no-cli-pager",
		longValued: "--secret-id --region --profile --query --output --version-id --version-stage",
		touches:    optionSecret([]string{"secretsmanager", "get-secret-value"}, 0, "--secret-id"),
	},
	"gcloud": {
		longValued: "--secret --project --format --account",
		touches:    optionSecret([]string{"secrets", "versions", "access"}, 1, "--secret"),
	},
}

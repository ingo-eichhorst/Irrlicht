package access

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const (
	testDir  = "/work/app"
	testHome = "/home/me"
	// content stands wherever a command holds something that must never be kept.
	content = "MARKER-content"
)

// read returns the targets of command as "area use name", and whether a part of
// it could not be read.
func read(command string) (targets []string, unknown bool) {
	var c Call
	c.AddCommand(command, testDir, testHome)
	for _, t := range c.Targets {
		if t.Source != FromCommand {
			return []string{"wrong source " + string(t.Source)}, c.Unknown
		}
		targets = append(targets, fmt.Sprintf("%s %s %s", t.Area, t.Use, t.Name))
	}
	return targets, c.Unknown
}

func TestAddCommand_Reads(t *testing.T) {
	cases := []struct {
		command string
		want    string // targets, separated by "; "
	}{
		{"cat a.txt /etc/hosts ~/notes.md", "file read /work/app/a.txt; file read /etc/hosts; file read /home/me/notes.md"},
		{"cat 'with space.txt' \"app/(a)/[id].tsx\" b\\ c", "file read /work/app/with space.txt; file read /work/app/app/(a)/[id].tsx; file read /work/app/b c"},
		{"cat $HOME/a \"${HOME}/b\"", "file read /home/me/a; file read /home/me/b"},
		{"cat '~/a'", "file read /work/app/~/a"},
		{"cd sub && cat ../x | head && cat y; cat /z", "file read /work/app/x; file read /work/app/sub/y; file read /z"},
		{"cd /work/app; cat x", "file read /work/app/x"}, // no other directory, whether it worked or not
		{"cd sub; cd /a && cat x", "file read /a/x"},
		{"cd && ls", "file read /home/me"},
		{"ls", "file read /work/app"},
		{"ls -la src # a comment", "file read /work/app/src"},
		{"nl -ba a.go | sed -n '1,20p' | head -5", "file read /work/app/a.go"},
		{"sed -n '/^func/,/^}/p' a.go", "file read /work/app/a.go"},
		{"sed -i '' 's/" + content + "/x/g' a.go", "file written /work/app/a.go"},
		{"sed -i.bak -E 's|" + content + "|\\|x|' a.go b.go", "file written /work/app/a.go; file written /work/app/b.go"},
		{"sed -i -e 's/" + content + "/x/' a.go", "file written /work/app/a.go"},
		{"sed -i .bak 's/password=" + content + "/x/' a.go", "file written /work/app/a.go"}, // macOS: the suffix is a word of its own
		{"sed -i '' -e 's/" + content + "/x/' a.go", "file written /work/app/a.go"},
		{"grep -rn '" + content + "' src lib", "file read /work/app/src; file read /work/app/lib"},
		{"grep -e '" + content + "' --include='*.go' -r", "file read /work/app"},
		{"cat a | grep " + content, "file read /work/app/a"},
		{"rg -n '" + content + "' --glob '*.go'", "file read /work/app"},
		{"cat a | rg " + content, "file read /work/app/a"},
		{"rg --files -g '*.md' docs", "file read /work/app/docs"},
		{"find src -name '*.go' -type f -not -path './x/*'", "file read /work/app/src"},
		{"awk -F: -v n=" + content + " '{print $1}' /etc/passwd", "file read /etc/passwd"},
		{"jq -r '." + content + "' a.json", "file read /work/app/a.json"},
		{"echo " + content + " > out.txt 2>/dev/null", "file written /work/app/out.txt"},
		{"echo " + content + " >>log 2>&1", "file written /work/app/log"},
		{"wc -l < in.txt", "file read /work/app/in.txt"},
		{"cat > new.py <<'EOF'\nimport " + content + "\n$(rm x)\nEOF\ncat new.py", "file written /work/app/new.py; file read /work/app/new.py"},
		{"cat <<-EOF > a\n\t" + content + "\n\tEOF", "file written /work/app/a"},
		{"cat <<'EOF' > a\n$KEY\nEOF", "file written /work/app/a"},
		{"cat <<EOF > a\n\\$KEY costs 5 $, exit $?\nEOF", "file written /work/app/a"},
		{"cat > a <<< '$KEY'", "file written /work/app/a"},
		{"cp -r a b dir/", "file read /work/app/a; file read /work/app/b; file written /work/app/dir"},
		{"mv a b", "file written /work/app/a; file written /work/app/b"},
		{"rm -rf build; mkdir -p build/x", "file written /work/app/build; file written /work/app/build/x"},
		{"ln -s ../target link", "file written /work/app/link"},
		{"chmod 755 run.sh", "file written /work/app/run.sh"},
		{"sort -o out in | tee -a copy", "file read /work/app/in; file written /work/app/out; file written /work/app/copy"},
		{"FOO=" + content + " cat a", "file read /work/app/a"},
		{"timeout 5s env A=" + content + " cat a", "file read /work/app/a"},
		{"/usr/bin/head -n 3 a", "file read /work/app/a"},
		{"bash -lc 'cd x && cat a'; cat b", "file read /work/app/x/a; file read /work/app/b"},
		{"echo done; echo \"exit=$?\"; pwd; date", ""},
		{"set -euo pipefail\ntrue; date -u -v-1d +%F", ""},
		{"command -v go", ""},

		{"curl -s 'https://user:" + content + "@API.example.com:8443/" + content + "?q=" + content + "#x'", "network reached api.example.com"},
		{"curl -sS -H 'Authorization: " + content + "' -u me:" + content + " -d '{\"k\":\"" + content + "\"}' -X POST https://api.example.com/v1 -o out.json",
			"network reached api.example.com; file written /work/app/out.json"},
		{"curl -d @body.json --url 'http://[::1]:80/'", "network reached ::1; file read /work/app/body.json"},
		{"curl -fsSL localhost:8080/health", "network reached localhost"},
		{"curl -s https://api.example.com/x?q=" + content + "&b=*", "network reached api.example.com"},
		{"curl http://api.example.com?q=[1]", "network reached api.example.com"},
		{"psql postgres://db.internal/shop?sslmode=x -c 'select 1'", "network reached db.internal; database reached shop"},
		{"wget -q -O - https://example.com/" + content, "network reached example.com"},
		{"git clone https://" + content + "@github.com/o/r.git dir", "network reached github.com; file written /work/app/dir"},
		{"git clone --depth 1 git@github.com:o/r.git dir", "network reached github.com; file written /work/app/dir"},
		{"scp a.txt me@host.example:/srv/" + content, "file read /work/app/a.txt; network reached host.example"},

		{"sqlite3 -readonly app.db 'select " + content + " from t'", "database reached /work/app/app.db"},
		{"sqlite3 'file:/data/app.db?mode=ro&key=" + content + "' 'select 1'", "database reached /data/app.db"},
		{"sqlite3 'file:app.db?mode=ro' 'select 1'", "database reached /work/app/app.db"},
		{"sqlite3 file:///data/app.db 'select 1'; sqlite3 'file:x?mode=memory' 'select 1'", "database reached /data/app.db"},
		{"psql -h db.internal -U me -d shop -c 'select " + content + "'", "database reached shop; network reached db.internal"},
		{"psql 'postgres://me:" + content + "@db.internal:5432/shop?sslmode=x' -Atc 'select 1'", "network reached db.internal; database reached shop"},
		{"mysql -h db -u me -p" + content + " -e 'select " + content + "' shop", "database reached shop; network reached db"},

		{"mysql -p -u me shop -e 'select 1'", "database reached shop"},

		{"security find-generic-password -s my-service -a someone -w", "secret read my-service"},
		{"op read op://vault/item/password", "secret read op://vault/item/password"},
		{"vault kv get -field=password secret/app", "secret read secret/app"},
		{"aws secretsmanager get-secret-value --secret-id prod/db --query SecretString --output text", "secret read prod/db"},
		{"gcloud secrets versions access latest --secret=api-key", "secret read api-key"},
		{"kubectl get secret app-token -n prod -o jsonpath='{.data.x}'", "secret read app-token"},
	}
	for _, c := range cases {
		got, unknown := read(c.command)
		if s := strings.Join(got, "; "); s != c.want || unknown {
			t.Errorf("%s\n got %q, unknown %v\nwant %q, unknown false", c.command, s, unknown, c.want)
		}
	}
}

// Each of these touches, or may touch, something its text does not name. What is
// certain in it is still there.
func TestAddCommand_SaysWhatItCannotRead(t *testing.T) {
	cases := []struct{ command, want string }{
		{"cat \"$FILE\"", ""},
		{"cat $FILE a", ""}, // $FILE can be an option that takes "a"
		{"cat *.go", ""},
		{"cat a{1,2}", ""},
		{"cat ~other/a", ""},
		{"cat $(ls)", ""},
		{"cat a; cat `ls`; cat b", "file read /work/app/a"},
		{"cat a && for f in x y; do cat $f; done", "file read /work/app/a"},
		{"if true; then cat a; fi", ""},
		{"(cd x; cat a)", ""},
		{"f() { cat a; }; f", ""},
		{"cat <(echo a)", ""},
		{"python3 - <<'EOF'\nopen('" + content + "')\nEOF\ncat a", "file read /work/app/a"},
		{"cat <<EOF > a\n$(cat b)\nEOF", "file written /work/app/a"},
		{"cat <<EOF > a\nkey: $KEY\nEOF", "file written /work/app/a"}, // as "echo $KEY"
		{"cat <<EOF\na \\\\${KEY}\nEOF", ""},
		{"cat <<< \"$KEY\"", ""},
		{"cat 'a", ""},
		{"cat a <<'EOF'\n" + content, ""},
		{"make build", ""},
		{"./cat a", ""},
		{"cat --unknown a", ""},
		{"head -Z " + content + " a", ""},
		{"grep --unknown " + content + " a", ""},
		{"grep", ""},
		{"xargs cat < a", "file read /work/app/a"},
		{"find . -name x -exec cat {} +", ""},
		{"find . -name x -delete", "file read /work/app"},
		{"awk '{print > \"" + content + "\"}' a", "file read /work/app/a"},
		{"sed 's/a/b/w " + content + "' a", "file read /work/app/a"},
		{"sed -f script a", "file read /work/app/script; file read /work/app/a"},
		{"cd \"$D\" && cat a /b", "file read /b"},
		{"cd x || cat a", ""},
		{"cd x | true; cat a", ""},
		{"eval 'cat a'; cat b", ""},
		{"HOME=/x; cat ~/a", ""},
		{"curl \"$URL\"", ""},
		{"curl -H \"Authorization: Bearer $KEY\" https://h.example/x -o out", "network reached h.example; file written /work/app/out"},
		{"curl \"https://h.example/users/$ID?q=$Q\"", "network reached h.example"},
		{"curl https://h.example/users/$ID", ""}, // it may hold another URL
		{"curl \"https://h.example$X/\" \"https://me:$PW@h.example/\" https://b.example", "network reached b.example"},
		{"curl \"-o$X\" a https://h.example", ""},
		{"curl -d \"@a$X\" https://h.example", "network reached h.example"},
		{"curl https://h.example/{a,b} -o x", ""},
		{"grep \"a $X\" src", "file read /work/app/src"},
		{"cat \"a/$X\" b", "file read /work/app/b"},
		{"cat \"a$@\" b", ""},
		{"sqlite3 app.db \"select $X\"", "database reached /work/app/app.db"},
		{"psql -d \"shop_$X\" -h \"db$N\" -c 'select 1'", ""},
		{"psql \"postgres://me@db.internal/shop$X\" -c 'select 1'", "network reached db.internal"},
		{"scp a \"me@host$N:/x\"", "file read /work/app/a"},
		{"security find-generic-password -s \"svc-$X\" -w", ""},
		{"kubectl get secret \"app-$X\"", ""},
		{"curl -O https://example.com/" + content, "network reached example.com"},
		{"curl --proxy http://p https://example.com", ""},
		{"curl 'https://{a,b}.example.com'", ""},
		{"curl", ""},
		{"wget https://example.com/" + content, "network reached example.com"},
		{"git clone https://github.com/o/" + content, "network reached github.com"},
		{"git status", ""},
		{"ssh me@host.example 'cat " + content + "'", "network reached host.example"},
		{"echo $API_KEY", ""},
		{"echo \"$1\"", ""},
		{"env", ""},
		{"export", ""},
		{"set", ""},
		{"sqlite3 app.db '.import " + content + " t'", "database reached /work/app/app.db"},
		{"sqlite3 app.db \"attach '" + content + "' as b\"", "database reached /work/app/app.db"},
		{"psql 'host=h password=" + content + " dbname=x' -c 'select 1'", ""},
		{"psql -d shop -f q.sql", "database reached shop; file read /work/app/q.sql"},
		{"psql -d shop -c '\\copy t to " + content + "'", "database reached shop"},
		{"security add-generic-password -s svc -a me -w " + content, ""},
		{"security find-generic-password -a " + content, ""},
		{"kubectl get secrets", ""},
		{"kubectl get pods", ""},
		{"bash -c \"cat $F\"", ""},
		{"bash script.sh", ""},
		{"cat a &", "file read /work/app/a"},

		// The directory is known only behind "cd x &&".
		{"cd x; cat a", ""},
		{"cd x && cat a; cat b", "file read /work/app/x/a"},
		{"cd x && cat a || cat b", "file read /work/app/x/a"},
		{"cd x && true & cat b", ""},
		{"test -d x && cd x; cat a", ""},
		{"if [ -d x ]; then cd x; fi; cat a /b", "file read /b"},
		{"if [ -d x ]\nthen\ncd x && cat c\nfi\ncat a", ""},
		{"if cd x; then echo ok; fi; cat a", ""},
		{"! cd x; cat a", ""},
		{"{ cd x && cat a; }", ""},
		{"function f {\ncd /x && cat a\n}", ""},
		{"env cd x && cat a", ""},

		// Words that stand where a file could, and are none.
		{"sed -i bak -e 's/a/b/' f", "file written /work/app/f"},
		{"sed -i 's/a/" + content + "/;s/c/d/' f", "file written /work/app/f"},
		{"less '+/" + content + "' a", "file read /work/app/a"},
		{"less +50 a", "file read /work/app/a"},
		{"psql -d shop -c 'select 1' -o '|grep " + content + "'", "database reached shop"},
		{"sqlite3 'file:a%20b.db' 'select 1'", ""},
		{"chmod +a '" + content + " allow read' a", ""},
		{"ls -T 4 a", ""},
		{"cmp a b 10 20", ""},
		{"mysql -u me -p " + content + " shop -e 'select 1'", ""},
		{"mysql -u me -p " + content + " -e 'select 1'", ""},
		{"mysql --password " + content + " -e 'select 1'", ""},
		{"mysql a b -e 'select 1'", ""},
		{"cat 'a=b' 'a|b' 'a?b' c", "file read /work/app/c"},

		// Here-documents that end later than it looks.
		{"cat <<$EOF\nfoo\n\nrm " + content + "\n$EOF", ""},
		{"cat <<EOF > out\nline one \\\nEOF\nrm " + content + "\nEOF", "file written /work/app/out"},

		// What is touched without a name.
		{"curl --data-urlencode 'pw@/etc/hosts' https://h.example/x", "network reached h.example"},
		{"awk 'BEGIN{print ENVIRON[\"KEY\"]}'", ""},
		{"export -p", ""},
		{"date -r a", ""},
		{"cat a >& $LOG", "file read /work/app/a"},
	}
	for _, c := range cases {
		got, unknown := read(c.command)
		want := c.want
		if c.command == "cat a &" { // the shell goes on, and the file is certain
			if unknown {
				t.Errorf("%s: unknown, want it read", c.command)
			}
		} else if !unknown {
			t.Errorf("%s: read as %q, want it marked unknown", c.command, got)
		}
		if s := strings.Join(got, "; "); s != want {
			t.Errorf("%s\n got %q\nwant %q", c.command, s, want)
		}
	}
}

// A relative path needs a directory to start from.
func TestAddCommand_WithoutDirectory(t *testing.T) {
	var c Call
	c.AddCommand("cat a /b ~/c", "", "")
	if want := []Target{{File, "/b", Read, FromCommand}}; !slices.Equal(c.Targets, want) || !c.Unknown {
		t.Fatalf("got %+v unknown %v, want %+v unknown true", c.Targets, c.Unknown, want)
	}
}

// Whatever is put in the places of a command that hold no name, it is in no
// target. The words are taken from a list because it is their shape that could
// turn the reading: an option, an operator, a quote.
func TestAddCommand_ContentIsNeverAName(t *testing.T) {
	shapes := []string{content, "-" + content, "--" + content + "=x", "/" + content, "@" + content, "a;" + content, "a\n" + content, "a' " + content, "a\" " + content, "$(" + content + ")", "EOF\n" + content, "a\\", content + "/b"}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	templates := []string{
		"grep -n %s a", "grep -e %s a", "rg %s", "sed 's/x/%.0sy/' a; echo %s", "echo %s > a", "jq -n %s", "printf %s | cat",
		"curl -H %s https://h/", "curl -A %s https://h/", "curl --data-raw %s https://h/", "FOO=%s cat a", "sqlite3 a.db %s",
		"psql -d x -c %s", "head -n %s a", "security find-generic-password -s svc -a %s", "awk -v x=%s '{print}' a", "sort -t %s a",
		"sed -i .bak %s a", "sed -i %s a", "less +/%s a", "sqlite3 'file:a.db?key='%s 'select 1'", "psql -d x -o '|'%s -c 'select 1'",
		"mysql -u me -p %s x -e 'select 1'", "mysql -u me -p %s -e 'select 1'", "chmod +a %s a", "curl --data-urlencode x=%s https://h/",
	}
	checked := 0
	for _, tmpl := range templates {
		for _, s := range shapes {
			command := fmt.Sprintf(strings.ReplaceAll(tmpl, "%.0s", ""), quote(s))
			got, _ := read(command)
			checked++
			for _, target := range got {
				if strings.Contains(target, content) {
					t.Errorf("%q gives the target %q", command, target)
				}
			}
		}
	}
	if want := len(templates) * len(shapes); checked != want {
		t.Fatalf("checked %d commands, want %d", checked, want)
	}
}

func FuzzAddCommand(f *testing.F) {
	f.Add("cat a; grep 'x' b | sed -n 1p > c <<'E'\nE\n")
	f.Fuzz(func(t *testing.T, command string) {
		var c Call
		c.AddCommand(command, testDir, testHome) // must end, and not panic
		for _, target := range c.Targets {
			if target.Name == "" || target.Area == File && !strings.HasPrefix(target.Name, "/") {
				t.Fatalf("%q gives %+v", command, target)
			}
		}
	})
}

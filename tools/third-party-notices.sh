#!/usr/bin/env bash
# third-party-notices.sh — write, or check, the "Shipped third-party
# components" section of THIRD_PARTY_NOTICES.md.
#
# WHY. MIT, BSD-2/3-Clause and Apache-2.0 all require their notice to travel
# with every copy, binaries included. Up to v0.6.11 no release archive carried
# one, and THIRD_PARTY_NOTICES.md said dependency licences were out of scope.
#
# WHAT COUNTS AS SHIPPED, derived on every run and typed nowhere:
#   - every Go module a package under core/cmd/... links, for darwin and linux
#     (`go list -deps`, on both architectures and with cgo on and off, because
#     tools/build-release.sh builds with both). GOWORK=off: the module set is
#     core/go.mod's own.
#   - the Go standard library, which every Go binary contains.
#   - the Swift packages a non-test target of platforms/macos/Package.swift
#     uses, at the revision Package.resolved pins.
#   - the npm packages platforms/vscode/src imports, and what those depend on,
#     at the version package-lock.json pins. esbuild copies them into the .vsix,
#     although package.json calls them dev dependencies.
#     tools/build-release.sh compares this list with the finished bundle.
#
# WHERE THE TEXTS COME FROM: the licence files in the module's own directory
# (its root, and the directory of every package that is linked), GOROOT's
# LICENSE, the Swift package's repository at the pinned revision, and the npm
# tarball whose hash package-lock.json pins. They are copied verbatim, apart
# from CRLF line endings. The SPDX ids are recognised
# from the texts; a text this script does not recognise stops it, because a
# person has to read that licence first.
#
# Usage:
#   tools/third-party-notices.sh                  regenerate the section
#   tools/third-party-notices.sh --check          fail if a linked component
#                                                 has no complete entry. Reads
#                                                 no Swift or npm package, so
#                                                 it needs no network once the
#                                                 Go modules are downloaded.
#   tools/third-party-notices.sh --check --exact  also fail unless the file is
#                                                 byte for byte what a
#                                                 regeneration writes.
#                                                 tools/build-release.sh runs
#                                                 this before it builds.
#   --notices FILE   read and write FILE instead of <root>/THIRD_PARTY_NOTICES.md
#   --root DIR       work on the checkout at DIR (the tests use both)
#
# An entry whose version is behind only prints a note under plain --check: a
# routine version bump must not turn red for that, and --exact stops a release
# from shipping it.
#
# Exit status: 0 good, 1 a finding, 2 this script could not look. The two
# failures are kept apart, because "no component is missing" and "no component
# was read" must never read alike.
#
# Tests: tools/lib/third-party-notices_test.sh.
set -euo pipefail
export LC_ALL=C

# A git hook exports these, and the `git init` below must never act on the
# repository the hook runs in.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE

ME=third-party-notices
GO_STD="Go standard library"
BEGIN_MARK='<!-- BEGIN GENERATED: tools/third-party-notices.sh -->'
END_MARK='<!-- END GENERATED: tools/third-party-notices.sh -->'

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
NOTICES=""
MODE="write"
EXACT=0

die() { printf '%s: %s\n' "$ME" "$1" >&2; exit 2; }
usage() { sed -n '/^# Usage:/,/^# An entry/p' "$0" | sed -e '$d' -e 's/^# \{0,1\}//'; }

while [[ $# -gt 0 ]]; do
  case "$1" in
    --check) MODE=check; shift ;;
    --exact) EXACT=1; shift ;;
    --notices | --root)
      [[ $# -ge 2 && -n "$2" ]] || die "$1 needs a value"
      if [[ "$1" == --root ]]; then ROOT=$2; else NOTICES=$2; fi
      shift 2 ;;
    -h | --help) usage; exit 0 ;;
    *) printf '%s: unknown argument %s\n' "$ME" "$1" >&2; usage >&2; exit 2 ;;
  esac
done
[[ "$EXACT" == 0 || "$MODE" == check ]] || die "--exact goes with --check"
[[ -n "$NOTICES" ]] || NOTICES="$ROOT/THIRD_PARTY_NOTICES.md"
[[ -f "$NOTICES" ]] || die "no notices file at $NOTICES"
command -v go >/dev/null 2>&1 || die "go is not on PATH, so the linked modules cannot be listed"
command -v jq >/dev/null 2>&1 || die "jq is not on PATH, so the npm lockfile cannot be read"

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

# ---------------------------------------------------------------- components

# list_go_packages — $WORK/go-packages: module path, version, module directory
# and package directory of every linked package outside the main module.
list_go_packages() {
  local goos goarch cgo
  local format=$'{{$dir := .Dir}}{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}\t{{$dir}}{{end}}{{end}}'
  for goos in darwin linux; do
    for goarch in arm64 amd64; do
      for cgo in 0 1; do
        (cd "$ROOT/core" && GOWORK=off GOFLAGS=-mod=readonly CGO_ENABLED=$cgo GOOS=$goos GOARCH=$goarch \
          go list -deps -f "$format" ./cmd/...) >>"$WORK/go-packages.raw" \
          || die "go list failed in $ROOT/core for $goos/$goarch, so the linked modules are unknown"
      done
    done
  done
  sed '/^$/d' "$WORK/go-packages.raw" | sort -u >"$WORK/go-packages"
  [[ -s "$WORK/go-packages" ]] || die "go list named no third-party module under $ROOT/core/cmd"
}

# swift_packages <Package.swift> — the packages its non-test targets use. The
# text is cut at every `.target(`-like call and a cut that starts a test target
# is dropped, so an unusual manifest names a package too many, never too few.
swift_packages() {
  awk '
    { text = text $0 "\n" }
    END {
      kind = ""
      while (match(text, /\.(executableTarget|testTarget|target)\(/)) {
        packages(kind, substr(text, 1, RSTART - 1))
        kind = substr(text, RSTART, RLENGTH)
        text = substr(text, RSTART + RLENGTH)
      }
      packages(kind, text)
    }
    function packages(kind, body,    q) {
      if (kind == "" || kind == ".testTarget(") return
      while (match(body, /package:[ \t\n]*"[^"]+"/)) {
        split(substr(body, RSTART, RLENGTH), q, "\"")
        print q[2]
        body = substr(body, RSTART + RLENGTH)
      }
    }' "$1" | sort -u
}

# swift_pin <Package.resolved> <package> <key> — one value of its pin.
swift_pin() {
  awk -F'"' -v id="$2" -v key="$3" '
    $2 == "identity" { current = $4 }
    $2 == key && current == tolower(id) { print $4; exit }' "$1"
}

# npm_imports <directory> — the npm packages the TypeScript under it imports,
# without `vscode`, which the editor provides, and Node's own `node:` modules.
npm_imports() {
  find "$1" -type f -name '*.ts' -exec cat {} + \
    | { grep -oE "(from|import|require)[[:space:]]*\(?[[:space:]]*['\"][^'\"]+['\"]" || true; } \
    | sed -E "s/^[^'\"]*['\"]//; s/['\"]\$//" \
    | awk -F/ '/^\./ || /^node:/ || $0 == "vscode" { next } { print (/^@/ ? $1 "/" $2 : $1) }' | sort -u
}

# npm_closure <package-lock.json> — for the package names on stdin and all they
# depend on: name, version, tarball and integrity. A dependency is looked up as
# Node does it, in the nearest node_modules directory upward.
npm_closure() {
  jq -rRn --slurpfile lock "$1" '
    $lock[0].packages as $packages
    | def find($at; $name):
        ($at + (if $at == "" then "" else "/" end) + "node_modules/" + $name) as $key
        | if $packages[$key] then $key
          elif $at == "" then error("\($name) is not in the lockfile")
          else find($at | sub("(^|/)node_modules/(@[^/]+/)?[^/]+$"; ""); $name) end;
      def closure($done; $todo):
        if ($todo | length) == 0 then $done
        elif $done | index([$todo[0]]) then closure($done; $todo[1:])
        else $todo[0] as $key
          | closure($done + [$key]; $todo[1:] + [($packages[$key].dependencies // {} | keys[]) as $name | find($key; $name)]) end;
      closure([]; [inputs | find(""; .)])[]
    | . as $key | $packages[$key]
    | [($key | sub("^(.*/)?node_modules/"; "")), .version, .resolved, .integrity]
    | if all(. != null and . != "") then @tsv else error("\($key) has no version, tarball or integrity in the lockfile") end'
}

# list_components — $WORK/components: kind, name, version, source, one line
# each. The source is a directory, `location<space>revision` for Swift, or
# `tarball<space>integrity` for npm.
list_components() {
  local name version manifest="$ROOT/platforms/macos/Package.swift" resolved="$ROOT/platforms/macos/Package.resolved"
  local location revision extension="$ROOT/platforms/vscode"
  list_go_packages
  version=$(cd "$ROOT/core" && GOWORK=off go env GOVERSION) || die "go env GOVERSION failed"
  [[ -n "$version" ]] || die "go env GOVERSION is empty"
  printf 'std\t%s\t%s\t-\n' "$GO_STD" "$version" >"$WORK/components"
  cut -f1-3 "$WORK/go-packages" | sort -u | sed $'s/^/go\t/' >>"$WORK/components"

  [[ -f "$manifest" && -f "$resolved" ]] || die "no Package.swift or Package.resolved under $ROOT/platforms/macos"
  swift_packages "$manifest" >"$WORK/swift-packages"
  [[ -s "$WORK/swift-packages" ]] || die "no package found in the non-test targets of $manifest"
  while IFS= read -r name; do
    location=$(swift_pin "$resolved" "$name" location)
    revision=$(swift_pin "$resolved" "$name" revision)
    version=$(swift_pin "$resolved" "$name" version)
    [[ -n "$location" && -n "$revision" ]] || die "$resolved pins no revision for $name"
    printf 'swift\t%s\t%s\t%s %s\n' "$name" "${version:-$revision}" "$location" "$revision" >>"$WORK/components"
  done <"$WORK/swift-packages"

  [[ -n "$(find "$extension/src" -type f -name '*.ts' 2>/dev/null | head -n 1)" ]] \
    || die "no TypeScript source under $extension/src, so what the VS Code extension bundles is unknown"
  npm_imports "$extension/src" >"$WORK/npm-imports" || die "cannot read the imports under $extension/src"
  npm_closure "$extension/package-lock.json" <"$WORK/npm-imports" >"$WORK/npm-packages" \
    || die "cannot resolve the npm packages under $extension/src: $(tr '\n' ' ' <"$WORK/npm-imports")"
  sort -u "$WORK/npm-packages" | awk -F'\t' '{ printf "npm\t%s\t%s\t%s %s\n", $1, $2, $3, $4 }' >>"$WORK/components"
}

# ------------------------------------------------------------- licence texts

# licence_names — keep the file names on stdin that hold a licence or a notice.
licence_names() {
  grep -iE '^(un)?(licen[cs]e|copying|copyright|notice)([-_.].*)?$' | grep -vE '\.go$' || true
}

# not_a_licence <component> <file> — files the pattern above catches that hold
# no licence. modernc.org/memory's LICENSE-LOGO is one line, the web address
# of the project's logo, and the logo is compiled into nothing.
not_a_licence() {
  case "$1 $2" in
    "modernc.org/memory LICENSE-LOGO") return 0 ;;
    *) return 1 ;;
  esac
}

# spdx_ids <file> — the SPDX ids of the licence texts in the file, in the order
# they appear. Case, punctuation and line breaks are ignored. `COPYLEFT` stands
# for a text this script knows and will not wave through.
spdx_ids() {
  awk '
    { text = text " " tolower($0) }
    END {
      gsub(/[^a-z0-9]+/, " ", text)
      note("MIT", "permission is hereby granted free of charge to any person obtaining a copy")
      note("Apache-2.0", "apache license version 2 0 january 2004")
      note("Zlib", "the origin of this software must not be misrepresented")
      note("ISC", "permission to use copy modify and or distribute this software for any purpose with or without fee is hereby granted")
      note("Unlicense", "this is free and unencumbered software released into the public domain")
      note("LicenseRef-public-domain", "has been dedicated to the public domain")
      note("COPYLEFT", "general public license")
      note("COPYLEFT", "mozilla public license")
      note("COPYLEFT", "eclipse public license")
      note("COPYLEFT", "common development and distribution license")
      bsd = "redistribution and use in source and binary forms with or without modification are permitted provid"
      base = 0; rest = text
      while ((at = index(rest, bsd)) > 0) {
        base += at
        rest = substr(rest, at + 1)
        next_at = index(rest, bsd)
        body = next_at ? substr(rest, 1, next_at - 1) : rest
        if (index(body, "advertising materials mentioning features")) id = "BSD-4-Clause"
        else if (index(body, "endorse or promote products")) id = "BSD-3-Clause"
        else id = "BSD-2-Clause"
        found[++n] = id; where[n] = base
      }
      for (i = 1; i <= n; i++) {
        first = 0
        for (j = 1; j <= n; j++) if (where[j] && (!first || where[j] < where[first])) first = j
        if (!(found[first] in seen)) print found[first]
        seen[found[first]] = 1
        where[first] = 0
      }
    }
    function note(id, phrase,    at) {
      at = index(text, phrase)
      if (at) { found[++n] = id; where[n] = at }
    }' "$1"
}

# put_text <component> <file on disk> <name to print> — append one licence file
# to $WORK/texts, and its ids to $WORK/ids. The fence is one backtick longer
# than any run in the text, so no text can close it.
put_text() {
  local component=$1 file=$2 shown=$3 ids fence
  [[ -s "$file" ]] || die "$component: $shown is empty or unreadable"
  # A NOTICE or COPYRIGHT file holds attributions, and a list of third-party
  # notices repeats the licences of parts that are not compiled in, so none of
  # them says what the component itself is licensed under. A component with
  # nothing else ends up without an id, and render() refuses it.
  if ! printf '%s\n' "${shown##*/}" | grep -qiE '^(notice|copyright)|(3rd|third)[-_.]?party'; then
    ids=$(spdx_ids "$file")
    [[ -n "$ids" ]] || die "$component: no known licence in $shown. Read it, then teach spdx_ids() the text or not_a_licence() the file."
    ! grep -qx COPYLEFT <<<"$ids" || die "$component: $shown holds a copyleft licence. Its terms ask for more than a notice, so a person decides."
    printf '%s\n' "$ids" >>"$WORK/ids"
  fi
  fence=$(awk '
    { line = $0; while (match(line, /`+/)) { if (RLENGTH > longest) longest = RLENGTH; line = substr(line, RSTART + RLENGTH) } }
    END { n = longest < 3 ? 3 : longest + 1; while (n--) printf "`" }' "$file")
  {
    printf '\nFrom `%s`:\n\n%stext\n' "$shown" "$fence"
    awk '{ sub(/\r$/, ""); print }' "$file"
    printf '%s\n' "$fence"
  } >>"$WORK/texts"
}

# put_directory <component> <directory> <prefix> — every licence file in it.
put_directory() {
  local component=$1 dir=$2 prefix=$3 name
  # shellcheck disable=SC2012  # one name per line is what licence_names reads
  ls -1 "$dir" | licence_names >"$WORK/names" || die "$component: cannot read $dir"
  while IFS= read -r name; do
    [[ -f "$dir/$name" ]] || continue
    not_a_licence "$component" "$prefix$name" || put_text "$component" "$dir/$name" "$prefix$name"
  done <"$WORK/names"
}

put_go_std() {
  local goroot file
  goroot=$(cd "$ROOT/core" && GOWORK=off go env GOROOT) || die "go env GOROOT failed"
  # Homebrew moves the file one level up, beside libexec/.
  for file in "$goroot/LICENSE" "$goroot/../LICENSE"; do
    if [[ -f "$file" ]]; then
      put_text "$GO_STD" "$file" LICENSE
      return 0
    fi
  done
  die "$GO_STD: no LICENSE in $goroot or beside it"
}

# put_go_module <path> <directory> — its root, then every directory between
# the root and a linked package: klauspost/compress keeps the licence of its
# copied xxhash and snappy packages beside them.
put_go_module() {
  local path=$1 dir=$2 package
  [[ -d "$dir" ]] || die "$path: go list gives no module directory. Run: (cd core && go mod download)"
  put_directory "$path" "$dir" ""
  awk -F'\t' -v path="$path" '
    $1 == path {
      sub_dir = substr($4, length($3) + 2)
      while (sub_dir != "") { print sub_dir; if (!sub(/\/[^\/]*$/, "", sub_dir)) sub_dir = "" }
    }' "$WORK/go-packages" | sort -u >"$WORK/package-dirs"
  while IFS= read -r package; do
    put_directory "$path" "$dir/$package" "$package/"
  done <"$WORK/package-dirs"
}

# put_swift_package <name> <location> <revision> — from the repository at the
# pinned commit, without its file contents or history.
put_swift_package() {
  local name=$1 location=$2 revision=$3 file
  local repo="$WORK/swift-repo-$name" out="$WORK/swift-files-$name"
  mkdir -p "$repo" "$out"
  { git -C "$repo" init -q && git -C "$repo" remote add origin "$location" \
    && GIT_TERMINAL_PROMPT=0 git -C "$repo" fetch -q --depth 1 --filter=blob:none origin "$revision"; } \
    || die "$name: cannot fetch $revision from $location"
  git -C "$repo" ls-tree --name-only FETCH_HEAD | licence_names >"$WORK/swift-names"
  while IFS= read -r file; do
    git -C "$repo" show "FETCH_HEAD:$file" >"$out/$file" || die "$name: cannot read $file at $revision"
  done <"$WORK/swift-names"
  put_directory "$name" "$out" ""
}

# put_npm_package <name> <tarball> <integrity> — the licence files in the root
# of the published package, once its bytes match the lockfile's hash.
put_npm_package() {
  local name=$1 url=$2 integrity=$3 actual
  local tgz="$WORK/npm.tgz" out="$WORK/npm-files"
  rm -rf "$out" && mkdir -p "$out"
  [[ "$integrity" == sha512-* ]] || die "$name: the lockfile pins no sha512 integrity"
  curl -fsSL --max-time 60 -o "$tgz" "$url" || die "$name: cannot download $url"
  actual=$(openssl dgst -sha512 -binary "$tgz" | openssl base64 -A) || die "$name: cannot hash $url"
  [[ "sha512-$actual" == "$integrity" ]] || die "$name: $url does not match its integrity in the lockfile"
  tar -xzf "$tgz" -C "$out" --strip-components 1 || die "$name: cannot unpack $url"
  put_directory "$name" "$out" ""
}

# render — $WORK/section: the generated section, markers included.
render() {
  local kind name version source ids
  : >"$WORK/entries"
  : >"$WORK/index"
  # Descriptor 3, so that nothing the loop runs can eat the list.
  while IFS=$'\t' read -r kind name version source <&3; do
    : >"$WORK/texts"
    : >"$WORK/ids"
    case "$kind" in
      std) put_go_std ;;
      go) put_go_module "$name" "$source" ;;
      swift) put_swift_package "$name" "${source% *}" "${source##* }" ;;
      npm) put_npm_package "$name" "${source% *}" "${source##* }" ;;
      *) die "unknown component kind $kind" ;;
    esac
    ids=$(awk '!seen[$0]++ { printf "%s%s", sep, $0; sep = " AND " }' "$WORK/ids")
    [[ -n "$ids" ]] || die "$name $version carries no licence text, so its licence is unknown"
    printf '| %s | %s | %s |\n' "$name" "$version" "$ids" >>"$WORK/index"
    {
      printf '\n### %s\n\n- Version: %s\n- Licence: %s\n' "$name" "$version" "$ids"
      cat "$WORK/texts"
    } >>"$WORK/entries"
  done 3<"$WORK/components"
  {
    printf '%s\n\n' "$BEGIN_MARK"
    printf 'Written by `tools/third-party-notices.sh`; do not edit it by hand. The licence\n'
    printf 'column gives the SPDX ids of the texts each component carries, and every text\n'
    printf 'follows in full.\n\n'
    printf '| Component | Version | Licence |\n| --- | --- | --- |\n'
    cat "$WORK/index" "$WORK/entries"
    printf '\n%s\n' "$END_MARK"
  } >"$WORK/section"
}

# splice <notices> <out> — <out> is <notices> with the section replaced.
splice() {
  awk -v begin="$BEGIN_MARK" -v end="$END_MARK" -v section="$WORK/section" '
    $0 == begin { if (state != 0) bad = 1; state = 1; while ((getline line < section) > 0) print line; next }
    $0 == end { if (state != 1) bad = 1; state = 2; next }
    state != 1 { print }
    END { exit (bad || state != 2) ? 1 : 0 }' "$1" >"$2" \
    || die "$1 needs exactly one \"$BEGIN_MARK\" line followed by one \"$END_MARK\" line"
}

# --------------------------------------------------------------------- check

# entries <notices> — name, version, licence and number of licence-text lines
# of every entry in the generated section. It follows the fences, because the
# texts themselves hold headings and name other components: a search for a
# module's name in the whole file finds golang.org/x/sys in the notices of
# modernc.org/sqlite whether or not golang.org/x/sys has an entry.
entries() {
  awk -v begin="$BEGIN_MARK" -v end="$END_MARK" '
    function flush() { if (name != "") printf "%s\t%s\t%s\t%d\n", name, version, licence, lines; name = version = licence = ""; lines = 0 }
    fence != "" { if ($0 == fence) fence = ""; else if ($0 ~ /[^ \t]/) lines++; next }
    $0 == begin { inside = 1; next }
    $0 == end { flush(); inside = 0; next }
    !inside { next }
    /^```+text$/ { fence = substr($0, 1, length($0) - 4); next }
    /^### / { flush(); name = substr($0, 5); next }
    /^- Version: / { version = substr($0, 12); next }
    /^- Licence: / { licence = substr($0, 12); next }
    END { flush() }' "$1"
}

# compare <notices> <findings> — writes one line per finding: MISSING and
# INCOMPLETE are failures, `note` lines are not. Sets LINKED and NOTICED.
compare() {
  entries "$1" >"$WORK/found"
  : >"$2"
  awk -F'\t' -v std="$GO_STD" -v findings="$2" -v found="$WORK/found" '
    FILENAME == found { have[$1] = 1; version[$1] = $2; complete[$1] = ($2 != "" && $3 != "" && $4 > 0); next }
    {
      linked++; need[$2] = 1
      if (!($2 in have)) { print "MISSING     " $2 " " $3 " is linked and has no entry" >findings; next }
      if (!complete[$2]) { print "INCOMPLETE  " $2 " has an entry without its version, licence id or licence text" >findings; next }
      noticed++
      # The toolchain differs from host to host; --exact compares it on the
      # host that builds the release.
      if ($2 != std && version[$2] != $3) print "note        " $2 " is linked at " $3 "; its entry says " version[$2] >findings
    }
    END {
      for (name in have) if (!(name in need)) print "note        " name " has an entry and is no longer linked" >findings
      print linked + 0, noticed + 0
    }' "$WORK/found" "$WORK/components" >"$WORK/counts" || die "could not compare $1 with the linked components"
  read -r LINKED NOTICED <"$WORK/counts" || die "the comparison with $1 gave no counts"
  [[ "$LINKED" -gt 0 ]] || die "no linked component was compared"
}

list_components

if [[ "$MODE" == write ]]; then
  compare "$NOTICES" "$WORK/findings"
  before=$NOTICED
  render
  splice "$NOTICES" "$WORK/new"
  compare "$WORK/new" "$WORK/findings"
  [[ "$LINKED" == "$NOTICED" && ! -s "$WORK/findings" ]] \
    || { cat "$WORK/findings" >&2; die "the section just written does not pass its own check; $NOTICES is unchanged"; }
  cat "$WORK/new" >"$NOTICES"
  printf '%s: %s linked component(s); with a notice: %s before, %s after\n' "$ME" "$LINKED" "$before" "$NOTICED"
  exit 0
fi

compare "$NOTICES" "$WORK/findings"
sort "$WORK/findings" >&2
printf '%s: %s linked component(s), %s with a complete entry in %s\n' "$ME" "$LINKED" "$NOTICED" "$NOTICES"
if [[ "$NOTICED" != "$LINKED" ]]; then
  printf '%s: run tools/third-party-notices.sh and commit the result\n' "$ME" >&2
  exit 1
fi

if [[ "$EXACT" == 1 ]]; then
  render
  splice "$NOTICES" "$WORK/new"
  if ! cmp -s "$NOTICES" "$WORK/new"; then
    printf '%s: %s is out of date. A regeneration changes:\n' "$ME" "$NOTICES" >&2
    diff "$NOTICES" "$WORK/new" | sed -n '1,20p' >&2 || true
    printf '%s: run tools/third-party-notices.sh and commit the result\n' "$ME" >&2
    exit 1
  fi
  printf '%s: identical to a regeneration\n' "$ME"
fi

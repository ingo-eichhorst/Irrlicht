#!/usr/bin/env bash
# third-party-notices_test.sh — tools/third-party-notices.sh, and the release
# script's half of the same duty: every archive carries the file.
#
#   1. The committed THIRD_PARTY_NOTICES.md passes --check. Remove an entry and
#      the check names it and fails. This is the mutation the check owes, since
#      it has no "before the fix" to run red.
#   2. A small checkout with modules, a Swift package and npm packages of its
#      own drives the generator: which licence files it takes, what it copies verbatim, and
#      each way it refuses.
#   3. tools/build-release.sh's own copy_notices, require_notices and
#      require_vsix_notices, executed, and used for every archive it makes.
#
# No network: section 2's modules are local directories, its Swift package is a
# local git repository and its npm packages are file:// tarballs. Section 1 needs core/'s modules downloaded, as
# every Go gate does.
set -uo pipefail
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE

cd "$(dirname "$0")/../.." || { echo "FAIL: cannot cd to the repo root" >&2; exit 1; }
SCRIPT="$PWD/tools/third-party-notices.sh"
RELEASE=tools/build-release.sh
fails=0
pass() { printf 'PASS: %s\n' "$1"; }
fail() { printf 'FAIL: %s\n' "$1"; fails=$((fails + 1)); }
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

# run <args...> — the script under test; sets OUT and ST.
run() { OUT=$("$SCRIPT" "$@" 2>&1); ST=$?; }
# expect <status> <what> [text the output must hold]
expect() {
  if [[ "$ST" != "$1" ]]; then fail "$2: exit $ST, want $1. Output: $(head -c 600 <<<"$OUT")"
  elif [[ -n "${3:-}" && "$OUT" != *"$3"* ]]; then fail "$2: no [$3] in: $(head -c 600 <<<"$OUT")"
  else pass "$2"; fi
}

# drop_entry <file> <component> — remove its entry, fence-aware, and prove that
# something went: a removal that matched nothing would test the clean file.
drop_entry() {
  local before after
  before=$(wc -l <"$1")
  awk -v name="$2" '
    fence != "" { if ($0 == fence) fence = ""; if (!drop) print; next }
    /^### / { drop = ($0 == "### " name) }
    /^<!-- END GENERATED/ { drop = 0 }
    /^```+text$/ { fence = substr($0, 1, length($0) - 4) }
    !drop { print }' "$1" >"$1.new" && mv "$1.new" "$1"
  after=$(wc -l <"$1")
  [[ "$after" -lt "$before" ]] || { echo "FAIL: fixture removed nothing for $2" >&2; exit 1; }
}

echo "== 1. the committed file =="
run --check
expect 0 "every linked component has an entry" "linked component(s)"
cp THIRD_PARTY_NOTICES.md "$TMP/one.md"
drop_entry "$TMP/one.md" golang.org/x/sys
grep -q 'golang\.org/x/sys' "$TMP/one.md" \
  && pass "with its entry gone, golang.org/x/sys is still named inside another component's notices" \
  || fail "golang.org/x/sys is no longer named elsewhere: this case needs another component that is"
run --check --notices "$TMP/one.md"
expect 1 "removing one module's entry fails the check" "MISSING     golang.org/x/sys "
[[ "$(grep -c '^MISSING' <<<"$OUT")" == 1 ]] && pass "...and names only that one" || fail "other components were named too: $OUT"
cp THIRD_PARTY_NOTICES.md "$TMP/two.md"
drop_entry "$TMP/two.md" "Go standard library"
drop_entry "$TMP/two.md" Sparkle
drop_entry "$TMP/two.md" ws
run --check --notices "$TMP/two.md"
expect 1 "removing the standard library's entry fails the check" "MISSING     Go standard library "
expect 1 "removing the Swift package's entry fails the check" "MISSING     Sparkle "
expect 1 "removing the npm package the VS Code extension bundles fails the check" "MISSING     ws "

echo "== 2. the generator, on a small checkout =="
MIT='Permission is hereby granted, free of charge, to any person obtaining a copy
of this software, to deal in the Software without restriction.'
BSD2='Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are met:'

# npm_pin <dir> <package> — pack <dir>/npm/<package> as the registry does, and
# print the lockfile fields that pin the result.
npm_pin() {
  local tgz="$1/npm/${2//\//-}.tgz"
  tar -czf "$tgz" -C "$1/npm/$2" package || return 1
  printf '"resolved": "file://%s", "integrity": "sha512-%s"' "$tgz" "$(openssl dgst -sha512 -binary "$tgz" | openssl base64 -A)"
}

# new_checkout <dir> — an app that links dep/inner everywhere and linuxonly on
# Linux, whose macOS target uses Widget and whose test target uses TestKit. Its
# VS Code extension imports @acme/sock, which needs its own nested copy of tiny.
new_checkout() {
  local r=$1 m revision
  mkdir -p "$r/core/cmd/app" "$r/dep/inner" "$r/dep/unused" "$r/linuxonly" "$r/widget" "$r/platforms/macos"
  printf 'module example.test/app\n\ngo 1.21\n\nrequire (\n\texample.test/dep v1.2.3\n\texample.test/linuxonly v0.1.0\n)\n\nreplace (\n\texample.test/dep => ../dep\n\texample.test/linuxonly => ../linuxonly\n)\n' >"$r/core/go.mod"
  printf 'package main\n\nimport _ "example.test/dep/inner"\n\nfunc main() {}\n' >"$r/core/cmd/app/main.go"
  printf 'package main\n\nimport _ "example.test/linuxonly"\n' >"$r/core/cmd/app/app_linux.go"
  for m in dep linuxonly; do printf 'module example.test/%s\n\ngo 1.21\n' "$m" >"$r/$m/go.mod"; done
  printf 'package linuxonly\n' >"$r/linuxonly/l.go"
  printf 'package inner\n' >"$r/dep/inner/i.go"
  printf 'package unused\n' >"$r/dep/unused/u.go"
  printf 'Copyright (c) Dep\n\n%s\n' "$MIT" >"$r/dep/LICENSE"
  printf 'Dep\nThis product includes the NOTICE text.\n' >"$r/dep/NOTICE"
  # Windows line endings, and a fence and a heading the output must not obey.
  printf 'Copyright (c) Inner\r\n```\r\n### Widget\r\n```\r\n%s\r\n' "$BSD2" >"$r/dep/inner/LICENSE.txt"
  printf 'Copyright (c) Unused\n%s\n' "$MIT" >"$r/dep/unused/LICENSE"
  printf 'Copyright (c) LinuxOnly\n%s\n' "$MIT" >"$r/linuxonly/COPYING"
  printf 'Copyright (c) Widget\n%s\n' "$MIT" >"$r/widget/LICENSE"
  { git -C "$r/widget" init -q && git -C "$r/widget" add -A \
    && git -C "$r/widget" -c user.name=t -c user.email=t@example.test commit -qm widget \
    && revision=$(git -C "$r/widget" rev-parse HEAD); } || { echo "FAIL: no fixture git repository" >&2; exit 1; }
  cat >"$r/platforms/macos/Package.swift" <<SWIFT
let package = Package(targets: [
    .executableTarget(name: "App", dependencies: [
        .product(name: "WidgetKit", package: "Widget"),
    ]),
    .testTarget(name: "Tests", dependencies: [
        "App", .product(name: "TestKit", package: "TestKit"),
    ]),
])
SWIFT
  cat >"$r/platforms/macos/Package.resolved" <<JSON
{ "pins" : [
    {
      "identity" : "widget",
      "location" : "$r/widget",
      "state" : {
        "revision" : "$revision",
        "version" : "3.0.1"
      }
    }
] }
JSON
  mkdir -p "$r/npm/@acme/sock/package" "$r/npm/tiny/package" "$r/platforms/vscode/src/sub"
  printf 'Copyright (c) Sock\n%s\n' "$MIT" >"$r/npm/@acme/sock/package/LICENSE"
  printf 'Copyright (c) Tiny\n%s\n' "$MIT" >"$r/npm/tiny/package/license.md"
  cat >"$r/platforms/vscode/src/extension.ts" <<'TS'
import * as vscode from 'vscode';
import { readFileSync } from 'node:fs';
import { local } from './sub/local';
TS
  # A specifier on its own line, with a path inside the package.
  printf 'import {\n  Sock,\n} from "@acme/sock/client";\n' >"$r/platforms/vscode/src/sub/local.ts"
  cat >"$r/platforms/vscode/package-lock.json" <<JSON
{ "lockfileVersion": 3, "packages": {
  "": { "devDependencies": { "@acme/sock": "^4", "bundler": "^1", "tiny": "^1" } },
  "node_modules/@acme/sock": { "version": "4.5.6", $(npm_pin "$r" @acme/sock), "dependencies": { "tiny": "^2" } },
  "node_modules/@acme/sock/node_modules/tiny": { "version": "2.0.0", $(npm_pin "$r" tiny) },
  "node_modules/tiny": { "version": "1.0.0", "resolved": "file:///nowhere", "integrity": "sha512-x" },
  "node_modules/bundler": { "version": "1.0.0", "resolved": "file:///nowhere", "integrity": "sha512-x" }
} }
JSON
  printf 'intro stays\n\n<!-- BEGIN GENERATED: tools/third-party-notices.sh -->\n<!-- END GENERATED: tools/third-party-notices.sh -->\n\noutro stays\n' >"$r/THIRD_PARTY_NOTICES.md"
}

R="$TMP/checkout"
N="$R/THIRD_PARTY_NOTICES.md"
new_checkout "$R"
run --root "$R" --check
expect 1 "before the first run nothing has an entry" "6 linked component(s), 0 with a complete entry"
run --root "$R"
expect 0 "the generator writes every component" "6 linked component(s); with a notice: 0 before, 6 after"
cp "$N" "$TMP/clean.md"
has() { if grep -qF -- "$1" "$N"; then pass "$2"; else fail "$2: no [$1]"; fi; }
hasnt() { if grep -qF -- "$1" "$N"; then fail "$2: found [$1]"; else pass "$2"; fi; }
has "This product includes the NOTICE text." "a NOTICE file is copied"
has "| example.test/dep | v1.2.3 | MIT AND BSD-2-Clause |" "the ids come from the texts, the linked package's own included"
has "### example.test/linuxonly" "a module only the Linux build links has an entry"
has "| Widget | 3.0.1 | MIT |" "the Swift package is read at its pinned revision"
has "| @acme/sock | 4.5.6 | MIT |" "an npm package the VS Code extension imports has an entry"
has "| tiny | 2.0.0 | MIT |" "so has what that package needs, in the copy nested under it"
hasnt "bundler" "a build tool the extension does not import has none"
has "Copyright (c) Inner" "a licence beside a linked package is copied"
hasnt "Copyright (c) Unused" "a licence beside a package nothing links is not"
hasnt "TestKit" "a package only a test target uses has no entry"
hasnt $'\r' "Windows line endings are gone"
has "outro stays" "the text after the section survives"
[[ "$(head -n 1 "$N")" == "intro stays" ]] && pass "the text before it too" || fail "the intro changed: $(head -n 1 "$N")"
run --root "$R"
expect 0 "a second run" "6 before, 6 after"
cmp -s "$N" "$TMP/clean.md" && pass "...changes nothing" || fail "a second run changed the file"
run --root "$R" --check --exact
expect 0 "--exact accepts a fresh file" "identical to a regeneration"

sed 's/^- Version: v1\.2\.3$/- Version: v1.2.2/' "$TMP/clean.md" >"$N"
run --root "$R" --check
expect 0 "a version that is behind is a note under --check" "is linked at v1.2.3; its entry says v1.2.2"
run --root "$R" --check --exact
expect 1 "...and a failure under --exact" "out of date"
sed 's/^Copyright (c) Widget$/Copyright (c) Nobody/' "$TMP/clean.md" >"$N"
run --root "$R" --check --exact
expect 1 "--exact catches an edited licence text" "Copyright (c) Widget"
awk '/^### Widget$/ && !fence { print; getline; print; getline; print; getline; print; skip = 1; next }
     /^````+text$/ { fence = 1 } /^````+$/ { fence = 0 }
     /^<!-- END/ { skip = 0 } !skip { print }' "$TMP/clean.md" >"$N"
run --root "$R" --check
expect 1 "an entry without its licence text fails the check" "INCOMPLETE  Widget "

# refuses <what> <text> — the generator exits 2 with the text and leaves the
# file alone. Each case breaks the checkout, and puts it back afterwards.
refuses() {
  cp "$TMP/clean.md" "$N"
  run --root "$R"
  expect 2 "$1" "$2"
  cmp -s "$N" "$TMP/clean.md" || fail "$1: the file was changed"
}
mv "$R/linuxonly/COPYING" "$TMP/COPYING"
refuses "a module with no licence file is refused" "example.test/linuxonly v0.1.0 carries no licence text"
echo "All rights reserved. Ask first." >"$R/linuxonly/COPYING"
refuses "a licence text it does not know is refused" "no known licence in COPYING"
printf '%s\nGNU General Public License\n' "$MIT" >"$R/linuxonly/COPYING"
refuses "a copyleft licence is refused, a permissive text beside it or not" "holds a copyleft licence"
mv "$TMP/COPYING" "$R/linuxonly/COPYING"
printf 'package main\n\nimport _ "example.test/nowhere"\n' >"$R/core/cmd/app/broken.go"
refuses "a module list go cannot produce is refused" "go list failed"
run --root "$R" --check
expect 2 "...by --check too: it could not look" "go list failed"
rm "$R/core/cmd/app/broken.go"
sed 's/executableTarget/testTarget/' "$R/platforms/macos/Package.swift" >"$TMP/Package.swift"
cp "$R/platforms/macos/Package.swift" "$TMP/Package.swift.good"
cp "$TMP/Package.swift" "$R/platforms/macos/Package.swift"
refuses "a manifest with no package in a shipped target is refused" "no package found"
cp "$TMP/Package.swift.good" "$R/platforms/macos/Package.swift"
echo "import x from 'unlocked';" >"$R/platforms/vscode/src/unlocked.ts"
refuses "an import the extension's lockfile does not hold is refused" "unlocked"
run --root "$R" --check
expect 2 "...by --check too" "unlocked"
rm "$R/platforms/vscode/src/unlocked.ts"
mv "$R/platforms/vscode/src" "$R/platforms/vscode/moved"
refuses "an extension without sources is refused" "no TypeScript source"
mv "$R/platforms/vscode/moved" "$R/platforms/vscode/src"
cp "$R/npm/tiny.tgz" "$TMP/tiny.tgz"
echo tampered >>"$R/npm/tiny.tgz"
refuses "an npm tarball that is not the one the lockfile pins is refused" "does not match its integrity"
cp "$TMP/tiny.tgz" "$R/npm/tiny.tgz"
cp "$TMP/clean.md" "$N"
run --root "$R" --check
expect 0 "the checkout is whole again after those cases" "6 linked component(s), 6 with"

printf 'no markers here\n' >"$N"
run --root "$R"
expect 2 "a file without the section's markers is refused" "needs exactly one"
run --root "$R" --check
expect 1 "...and to --check it is a file with no entries" "MISSING     Widget "
# Every tool but go: a PATH of links to what the script runs before it asks.
mkdir -p "$TMP/no-go"
for tool in bash dirname mktemp rm; do ln -s "$(command -v "$tool")" "$TMP/no-go/$tool"; done
OUT=$(PATH="$TMP/no-go" bash "$SCRIPT" --root "$R" --check 2>&1); ST=$?
expect 2 "without go the check says it cannot look" "go is not on PATH"

echo "== 3. the release script =="
functions=$(sed -n '/^NOTICE_FILES=(/p; /^copy_notices() {$/,/^}$/p; /^require_notices() {$/,/^}$/p; /^require_vsix_notices() {$/,/^}$/p' "$RELEASE")
[[ "$(grep -c '^}$' <<<"$functions")" == 3 ]] || { echo "FAIL: cannot find the three notices functions in $RELEASE" >&2; exit 1; }
mkdir -p "$TMP/stage"
echo binary >"$TMP/stage/irrlichd"
tar -czf "$TMP/bare.tar.gz" -C "$TMP/stage" .
OUT=$(bash -c "set -e; $functions"$'\n''copy_notices "$1"' _ "$TMP/stage" 2>&1); ST=$?
expect 0 "copy_notices runs"
cmp -s THIRD_PARTY_NOTICES.md "$TMP/stage/THIRD_PARTY_NOTICES.md" && cmp -s LICENSE "$TMP/stage/LICENSE" \
  && pass "...and copies both files" || fail "copy_notices left a file out"
tar -czf "$TMP/full.tar.gz" -C "$TMP/stage" .
OUT=$(bash -c "set -e; $functions"$'\n''require_notices "$1"' _ "$TMP/full.tar.gz" 2>&1); ST=$?
expect 0 "require_notices accepts a tarball that carries them"
OUT=$(bash -c "set -e; $functions"$'\n''require_notices "$1"' _ "$TMP/bare.tar.gz" 2>&1); ST=$?
expect 1 "require_notices refuses one that does not" "carries no THIRD_PARTY_NOTICES.md"

# vsix <name> <bundle text> [no-notices] — a packed extension at $TMP/<name>.
vsix() {
  rm -rf "$TMP/vsix" "$TMP/${1:?}" && mkdir -p "$TMP/vsix/extension/dist"
  printf '%s\n' "$2" >"$TMP/vsix/extension/dist/extension.js"
  [[ -n "${3:-}" ]] || cp THIRD_PARTY_NOTICES.md "$TMP/vsix/extension/"
  (cd "$TMP/vsix" && zip -qr "$TMP/$1" extension) || { echo "FAIL: no fixture .vsix" >&2; exit 1; }
  OUT=$(bash -c "$functions"$'\n''require_vsix_notices "$1"' _ "$TMP/$1" 2>&1); ST=$?
}
vsix good.vsix '// node_modules/ws/lib/sender.js'
expect 0 "require_vsix_notices accepts an extension whose bundled package has an entry"
vsix bare.vsix '// node_modules/ws/lib/sender.js' no-notices
expect 1 "...refuses one without the file" "carries no THIRD_PARTY_NOTICES.md"
vsix extra.vsix $'// node_modules/ws/lib/sender.js\n  "node_modules/ws/node_modules/@acme/left-pad/index.js"(exports) {'
expect 1 "...refuses one that bundles a package without an entry" "bundles @acme/left-pad"
vsix minified.vsix 'var a=1;'
expect 1 "...and one whose bundled packages it cannot see" "names no bundled package"

# unguarded <script> — tarballs it makes without a require_notices on the same
# path, and "no bundle copy" when the app bundle gets none before it is signed.
unguarded() {
  awk '
    match($0, /tar -czf "[^"]+"/) { made[substr($0, RSTART + 9, RLENGTH - 9)] = 1; n++ }
    match($0, /require_notices "[^"]+"/) { delete made[substr($0, RSTART + 16, RLENGTH - 16)] }
    /^ *require_vsix_notices "\$out" \|\| return 1$/ { extension = 1 }
    /^copy_notices "\$APP_CONTENTS\/Resources"$/ { bundled = 1 }
    /codesign --force/ && /"\$APP_BUNDLE"/ && !bundled { late = 1 }
    END {
      if (!n) print "no tarball found"
      for (t in made) print t
      if (!bundled || late) print "no bundle copy"
      if (!extension) print "no extension check"
    }' "$1"
}
[[ -z "$(unguarded "$RELEASE")" ]] && pass "every tarball is checked, and the app bundle gets the files before signing" \
  || fail "build-release.sh ships an archive without the notices: $(unguarded "$RELEASE")"
grep -v 'require_notices "$BUILD_DIR/${RELAY_NAME}' "$RELEASE" >"$TMP/release.sh"
[[ "$(unguarded "$TMP/release.sh")" == *RELAY_NAME* ]] && pass "dropping the relay's check is seen" || fail "dropping the relay's check went unseen"
grep -v '^copy_notices "$APP_CONTENTS' "$RELEASE" >"$TMP/release.sh"
[[ "$(unguarded "$TMP/release.sh")" == "no bundle copy" ]] && pass "dropping the app bundle's copy is seen" || fail "dropping the app bundle's copy went unseen"
grep -v '^ *require_vsix_notices "$out"' "$RELEASE" >"$TMP/release.sh"
[[ "$(unguarded "$TMP/release.sh")" == "no extension check" ]] && pass "dropping the extension's check is seen" || fail "dropping the extension's check went unseen"

echo
if [[ "$fails" -gt 0 ]]; then echo "$fails FAILED"; exit 1; fi
echo "ALL PASS"

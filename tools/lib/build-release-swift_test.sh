#!/usr/bin/env bash
# build-release-swift_test.sh — the Swift half of tools/build-release.sh: from
# whatever the selected toolchain can do, one universal app binary.
#
# The section runs as committed, cut out of the script, with a stand-in
# `swift` that behaves like one of three toolchains:
#
#   xcode27   Swift Build: both archs in one build, every build written to
#             out/Products/Release, SDK recorded as the deployment target.
#             Measured with Xcode 27.3 (Swift 6.4.4).
#   clt       the native build system without XCBuild: refuses both archs at
#             once, one directory per arch. Measured with the Command Line
#             Tools (Swift 6.3.3).
#   shared    one arch at a time AND one shared directory. No toolchain here
#             does this. It is what the script met when it picked the per-arch
#             route on Xcode 27.3, and `lipo` then got the same x86_64 file
#             twice, which stopped the release build.
#
# The binaries are real (cc), and so are lipo, vtool, otool and
# install_name_tool. Section 2 breaks the script one line at a time and
# requires each break to be seen.
#
# macOS only. test.yml runs this suite on macos-latest.
set -uo pipefail
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE

NAME=build-release-swift_test
if [[ "$(uname -s)" != Darwin ]]; then
  echo "NOT RUN: $NAME — lipo, vtool and install_name_tool are macOS-only; this is $(uname -s)"
  exit 0
fi
cd "$(dirname "$0")/../.." || { echo "FAIL: cannot cd to the repo root" >&2; exit 1; }
# Another script can stand in, to see this file fail against an old one.
RELEASE="${BUILD_RELEASE_SCRIPT:-tools/build-release.sh}"
for t in cc lipo vtool otool install_name_tool xcrun; do
  command -v "$t" >/dev/null 2>&1 || { echo "FAIL: $NAME — $t not found" >&2; exit 1; }
done

fails=0
pass() { printf 'PASS: %s\n' "$1"; }
fail() { printf 'FAIL: %s\n' "$1"; fails=$((fails + 1)); }
die() { echo "FAIL: $NAME — $1" >&2; exit 1; }
TMP=$(mktemp -d) || die "mktemp"
trap 'rm -rf "$TMP"' EXIT
SDK=$(xcrun --show-sdk-version) || die "xcrun names no SDK"
DEV_DIR="${DEVELOPER_DIR:-$(xcode-select -p)}"
[[ "$SDK" != 13.0 ]] || die "this SDK is the deployment target, so a wrong SDK record cannot be told from a right one"

# ---- the binaries the stand-in hands out -----------------------------------
echo 'int main(void) { return 0; }' >"$TMP/main.c"
# app <out> <recorded sdk> <arch>...
app() {
  local out="$1" sdk="$2" a flags=()
  shift 2
  for a in "$@"; do flags+=(-arch "$a"); done
  cc "${flags[@]}" -mmacosx-version-min=13.0 -Wl,-rpath,/usr/lib/swift \
    -Wl,-rpath,"$DEV_DIR/usr/lib/swift-6.2/macosx" -Wl,-headerpad_max_install_names \
    -o "$out" "$TMP/main.c" 2>"$TMP/cc.log" || die "cc: $(cat "$TMP/cc.log")"
  vtool -set-build-version macos 13.0 "$sdk" -replace -output "$out" "$out" 2>/dev/null || die "vtool cannot prepare $out"
}
mkdir -p "$TMP/good" "$TMP/old-sdk" "$TMP/bin"
for d in good:"$SDK" old-sdk:13.0; do
  app "$TMP/${d%%:*}/arm64" "${d#*:}" arm64
  app "$TMP/${d%%:*}/x86_64" "${d#*:}" x86_64
  app "$TMP/${d%%:*}/both" "${d#*:}" arm64 x86_64
done

cat >"$TMP/bin/swift" <<'STUB'
#!/bin/bash
# swift build [--package-path P | --scratch-path S] -c release --arch A... [--show-bin-path]
archs=() scratch="" show=0 product=Irrlicht
while [[ $# -gt 0 ]]; do
  case "$1" in
    --arch) archs+=("$2"); shift ;;
    --scratch-path) scratch="$2"; shift ;;
    --package-path) scratch="$2/.build"; product=probe; shift ;;
    --show-bin-path) show=1 ;;
  esac
  shift
done
arch="${archs[0]}"; [[ ${#archs[@]} -lt 2 ]] || arch=both
bins="$FIXTURES/old-sdk"
case "$TOOLCHAIN" in
  xcode27|shared) dir="$scratch/out/Products/Release" ;;
  clt) bins="$FIXTURES/good"; dir="$scratch/$arch-apple-macosx/release" ;;
esac
if [[ "$show" == 1 ]]; then echo "$dir"; exit 0; fi
echo "$product $arch" >>"$CALLS"
if [[ "$arch" == both && "$TOOLCHAIN" != xcode27 ]]; then
  echo "error: xcbuild executable at '/nowhere/xcbuild' does not exist or is not executable" >&2
  exit 1
fi
if [[ "$product" == Irrlicht && -n "${COMPILE_ERROR:-}" ]]; then echo "error: cannot find 'x' in scope" >&2; exit 1; fi
mkdir -p "$dir/Sparkle.framework"
[[ "$product" == Irrlicht && -n "${NO_OUTPUT:-}" ]] || cp "$bins/$arch" "$dir/$product"
[[ -z "${STALE:-}" ]] || touch -t 200001010000 "$dir/$product"
STUB
chmod +x "$TMP/bin/swift"

# section <script> — the Swift build, heading to bundle.
section() { sed -n '/^# ── 3\. Build Swift macOS app/,/^# Create \.app bundle$/p' "$1"; }

# build <toolchain> <script> [VAR=value...] — runs the section in an empty
# checkout; sets OUT, ST, BIN and CALLED (the builds it asked for).
build() {
  local root="$TMP/root"
  rm -rf "$root"
  mkdir -p "$root/platforms/macos/Irrlicht" "$root/.build"
  echo '// source' >"$root/platforms/macos/Irrlicht/App.swift"
  touch -t 202001010000 "$root/platforms/macos/Irrlicht/App.swift"
  { echo 'set -e; ROOT_DIR="$PWD"; BUILD_DIR=.build'; section "$2"; echo 'echo "SPARKLE=$SPARKLE_SRC"'; } >"$TMP/section.sh"
  : >"$TMP/calls"
  OUT=$(cd "$root" && env "${@:3}" TOOLCHAIN="$1" FIXTURES="$TMP" CALLS="$TMP/calls" PATH="$TMP/bin:$PATH" \
    /bin/bash "$TMP/section.sh" 2>&1)
  ST=$?
  BIN="$root/.build/Irrlicht-swift-universal"
  CALLED=$(paste -sd, - <"$TMP/calls")
}

# defects — what is wrong with the last build, one line each; empty when it is
# the binary a release needs.
defects() {
  local archs v
  [[ "$ST" == 0 ]] || { echo "exit $ST"; return; }
  archs=" $(lipo -archs "$BIN" 2>&1) "
  [[ "$archs" == *" arm64 "* && "$archs" == *" x86_64 "* ]] || echo "archs:$archs"
  v=$(vtool -show-build "$BIN" | awk '$1 == "sdk" || $1 == "minos" { print $1, $2 }' | sort | uniq -c | xargs)
  [[ "$v" == "2 minos 13.0 2 sdk $SDK" ]] || echo "versions: $v"
  for v in arm64 x86_64; do
    grep -q "path $DEV_DIR/" <<<"$(otool -arch "$v" -l "$BIN")" && echo "$v keeps the toolchain rpath"
    grep -q "path /usr/lib/swift " <<<"$(otool -arch "$v" -l "$BIN")" || echo "$v lost /usr/lib/swift"
  done
  [[ "$OUT" == *"SPARKLE=$TMP/root/.build/swift/"*Sparkle.framework* || "$OUT" == *"SPARKLE=/private$TMP/root/.build/swift/"*Sparkle.framework* ]] \
    || echo "no Sparkle.framework"
}

[[ "$(section "$RELEASE" | wc -l)" -gt 50 ]] || die "cannot find the Swift build section in $RELEASE"

echo "== 1. each toolchain =="
# good <toolchain> <the builds it takes>
good() {
  local d
  build "$1" "$RELEASE"
  d=$(defects)
  [[ -z "$d" ]] && pass "$1: a universal app that records SDK $SDK" || fail "$1: $d. Output: $(tail -c 600 <<<"$OUT")"
  [[ "$CALLED" == "$2" ]] && pass "$1: builds $2" || fail "$1: built $CALLED, want $2"
}
good xcode27 "probe both,Irrlicht both"
good clt "probe both,Irrlicht arm64,Irrlicht x86_64"
[[ "$OUT" == *"cannot build both archs at once: error: xcbuild executable at"* ]] \
  && pass "clt: the reason for the slower route is printed" || fail "clt: no reason in: $OUT"
[[ "$OUT" != *"Recording SDK"* ]] && pass "clt: a right SDK record is left alone" || fail "clt: rewrote a right SDK record"
good shared "probe both,Irrlicht arm64,Irrlicht x86_64"

# refused <toolchain> <what> <text> <VAR=value>
refused() {
  build "$1" "$RELEASE" "$4"
  [[ "$ST" != 0 && "$OUT" == *"$3"* ]] && pass "$1: $2 stops the build" \
    || fail "$1: $2: exit $ST, no [$3] in: $(tail -c 600 <<<"$OUT")"
}
for tc in xcode27 clt; do
  refused "$tc" "a compile error" "cannot find 'x' in scope" COMPILE_ERROR=1
  refused "$tc" "a missing binary" "Swift build output missing" NO_OUTPUT=1
  refused "$tc" "a binary older than the sources" "Stale Swift binary" STALE=1
done

echo "== 2. the script, broken =="
# broken <toolchain> <what> <defect text> <sed program> — the edit must change
# the script, and the result must show the defect.
broken() {
  sed "$4" "$RELEASE" >"$TMP/broken.sh"
  ! cmp -s "$RELEASE" "$TMP/broken.sh" || { fail "$2: the edit changed nothing"; return; }
  build "$1" "$TMP/broken.sh"
  local d; d="$(defects) $OUT"
  [[ "$(defects)" != "" && "$d" == *"$3"* ]] && pass "$1: $2 is seen" || fail "$1: $2 went unseen: $(tail -c 600 <<<"$d")"
}
broken shared "joining the two builds' own output, not the copies" "same architectures" \
  's#^    lipo -create -output "$SWIFT_BIN" .*#    lipo -create -output "$SWIFT_BIN" "$SWIFT_BIN_DIR/Irrlicht" "$SWIFT_BIN_DIR/Irrlicht"#'
broken clt "taking the one-build route without asking" "exit 1" 's/^if swift_builds_universal; then$/if true; then/'
broken xcode27 "keeping the recorded SDK" "2 sdk 13.0" 's/^if \[\[ "$(build_versions sdk)" != .*/if false; then/'
broken xcode27 "keeping the toolchain rpath" "keeps the toolchain rpath" 's/install_name_tool -delete_rpath .* ;;/: ;;/'

echo
if [[ "$fails" -gt 0 ]]; then echo "$fails FAILED"; exit 1; fi
echo "ALL PASS"

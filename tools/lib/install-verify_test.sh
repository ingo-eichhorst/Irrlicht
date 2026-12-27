#!/usr/bin/env bash
# install-verify_test.sh — what site/install.sh accepts before it changes
# anything: a download whose checksum matches and, on macOS, whose code
# signature is the developer's. A refused download must leave the installed app
# as it was.
#
# The installer runs as committed, as a subprocess, on a stand-in machine. Its
# downloads come from a folder instead of GitHub. codesign is the real one
# wherever a signature has to be REFUSED: the ad-hoc signed bundles below are
# what somebody without the developer's certificate can produce. Only where one
# has to be accepted does a stand-in answer, because no test can sign as the
# developer. That a published release does pass was checked by hand: every
# release from v0.4.7 to v0.6.12 does, and none before.
#
# SAFETY. The script replaces an app and starts it. HOME is a temp folder,
# IRRLICHT_TEST_APP_PATH moves the app, IRRLICHT_TEST_LSREGISTER keeps the
# stand-in out of LaunchServices, and the programs that stop processes, start
# apps or link into /usr/local/bin are stubs. The precondition below refuses to
# run when the script names the real app path anywhere else.
#
# macOS only (codesign, ditto). test.yml runs this suite on macos-latest.
set -uo pipefail
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE

NAME=install-verify_test
if [[ "$(uname -s)" != Darwin ]]; then
  echo "NOT RUN: $NAME — codesign and ditto are macOS-only; this is $(uname -s)"
  exit 0
fi
cd "$(dirname "$0")/../.." || { echo "FAIL: cannot cd to the repo root" >&2; exit 1; }
# Another script can stand in, to see this file fail against an old one.
INSTALL_SH="${INSTALL_SCRIPT:-$PWD/site/install.sh}"

fails=0
pass() { printf 'PASS: %s\n' "$1"; }
fail() { printf 'FAIL: %s\n' "$1"; fails=$((fails + 1)); }
die() { echo "FAIL: $NAME — $1" >&2; exit 1; }
for t in codesign ditto shasum tar /bin/dash; do
  command -v "$t" >/dev/null 2>&1 || die "$t not found"
done
WORK=$(mktemp -d) || die "mktemp"
trap 'rm -rf "$WORK"' EXIT

# precondition <script>: the real app path is named only as APP_PATH's default,
# in comments and in the --help text.
precondition() {
  local n
  n=$(grep -v '^ *#' "$1" | grep -v '^  •' | grep -c '/Applications/Irrlicht.app')
  [[ "$n" == 1 ]] && grep -q '^APP_PATH="${IRRLICHT_TEST_APP_PATH:-/Applications/Irrlicht.app}"$' "$1" &&
    grep -q 'IRRLICHT_TEST_LSREGISTER' "$1"
}
precondition "$INSTALL_SH" ||
  die "REFUSING TO RUN: $INSTALL_SH uses the real app path past IRRLICHT_TEST_APP_PATH, so this test could replace the installed app"

# ---- what the stand-in GitHub serves ----------------------------------------
# release <version>: a zip with an ad-hoc signed Irrlicht.app, a daemon tarball
# with an ad-hoc signed irrlichd, and their checksums.
release() {
  local d="$WORK/releases/$1" app
  app="$d/src/Irrlicht.app"
  mkdir -p "$app/Contents/MacOS" "$d/daemon/web"
  cp /usr/bin/true "$app/Contents/MacOS/Irrlicht"
  cat >"$app/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleExecutable</key><string>Irrlicht</string>
<key>CFBundleIdentifier</key><string>io.irrlicht.app</string>
<key>CFBundleShortVersionString</key><string>$1</string>
</dict></plist>
PLIST
  codesign --force --sign - "$app" 2>/dev/null || die "cannot sign the stand-in app ad hoc"
  codesign --verify --deep --strict "$app" 2>/dev/null || die "the stand-in app is not validly signed, so a refusal would prove nothing"
  ditto -c -k --keepParent "$app" "$d/Irrlicht-$1.zip" || die "ditto cannot pack the stand-in app"
  cp /usr/bin/true "$d/daemon/irrlichd"
  codesign --force --sign - --identifier irrlichd "$d/daemon/irrlichd" 2>/dev/null || die "cannot sign the stand-in daemon"
  echo '<title>' >"$d/daemon/web/index.html"
  tar -czf "$d/irrlichd-darwin-universal.tar.gz" -C "$d/daemon" . || die "tar"
  (cd "$d" && shasum -a 256 "Irrlicht-$1.zip" irrlichd-darwin-universal.tar.gz >checksums.sha256) || die "shasum"
}
for v in 0.4.6 0.6.9 0.6.12 0.6.13 9.9.9; do release "$v"; done

# ---- the stand-in machine ---------------------------------------------------
# machine <name>: a home with an installed app, and the stubs.
machine() {
  local root="$WORK/$1" t
  mkdir -p "$root/home/.local/share/irrlicht" "$root/bin" "$root/app/Irrlicht.app/Contents"
  echo old >"$root/app/Irrlicht.app/Contents/installed-before"
  printf '#!/bin/sh\nexit 1\n' >"$root/bin/pgrep"
  for t in pkill lsof launchctl open spctl ln lsregister; do
    printf '#!/bin/sh\necho "%s $*" >>"%s/calls"\nexit 0\n' "$t" "$root" >"$root/bin/$t"
  done
  # GET http://127.0.0.1:7837/state answers, so the installer does not wait.
  cat >"$root/bin/curl" <<STUB
#!/bin/sh
out="" url=""
while [ \$# -gt 0 ]; do
  case "\$1" in
    -o) out="\$2"; shift 2 ;;
    -m|--proto|--proto-redir) shift 2 ;;
    -*) shift ;;
    *) url="\$1"; shift ;;
  esac
done
case "\$url" in
  http://127.0.0.1:7837/state) exit 0 ;;
  https://github.com/ingo-eichhorst/Irrlicht/releases/download/v*) ;;
  *) echo "curl stub: unexpected \$url" >&2; exit 64 ;;
esac
rest="\${url#*/download/v}"
cp "$WORK/releases/\$rest" "\$out"
STUB
  chmod +x "$root/bin/"*
  printf '%s' "$root"
}

# accept_signature <root>: codesign says yes and records what it was asked.
accept_signature() {
  printf '#!/bin/sh\necho "codesign $*" >>"%s/calls"\nexit 0\n' "$1" >"$1/bin/codesign"
  chmod +x "$1/bin/codesign"
}

# install <root> <script> <args...>: sets OUT and RC.
install() {
  local root="$1" script="$2"
  shift 2
  OUT=$(env -i HOME="$root/home" PATH="$root/bin:/usr/bin:/bin:/usr/sbin:/sbin" \
    TMPDIR="$WORK" IRRLICHT_TEST_APP_PATH="$root/app/Irrlicht.app" \
    IRRLICHT_TEST_LSREGISTER="$root/bin/lsregister" \
    /bin/dash "$script" "$@" 2>&1)
  RC=$?
}
has() { [[ "$OUT" == *"$1"* ]]; }
untouched() { [[ -f "$1/app/Irrlicht.app/Contents/installed-before" ]] && ! grep -q '^open ' "$1/calls" 2>/dev/null; }
show() { printf '%s\n' "$OUT" | sed 's/^/      /'; }

# ---- 1. the full install -----------------------------------------------------
r=$(machine accepted); accept_signature "$r"
install "$r" "$INSTALL_SH" --version 9.9.9
if [[ $RC -eq 0 ]] && [[ -x "$r/app/Irrlicht.app/Contents/MacOS/Irrlicht" ]] &&
   [[ ! -e "$r/app/Irrlicht.app/Contents/installed-before" ]] && grep -q "^open $r/app/Irrlicht.app" "$r/calls"; then
  pass "a signed app replaces the installed one and is started"
else
  fail "a signed app was not installed (rc $RC)"; show
fi
if grep -q '^codesign .*anchor apple generic and certificate leaf\[subject.OU\] = "93Y3GMJAMV" and identifier "io.irrlicht.app"' "$r/calls"; then
  pass "the signature is checked for the developer's team and the app's identifier"
else
  fail "codesign was not asked for the team and the identifier: $(cat "$r/calls")"
fi

r=$(machine foreign)
install "$r" "$INSTALL_SH" --version 9.9.9
if [[ $RC -ne 0 ]] && has "not signed by Irrlicht's developer" && untouched "$r"; then
  pass "an app somebody else signed is refused and the installed app stays"
else
  fail "an app somebody else signed was not refused (rc $RC)"; show
fi

r=$(machine unsigned-era)
install "$r" "$INSTALL_SH" --version 0.4.6
if [[ $RC -ne 0 ]] && has "predates signed releases" && untouched "$r"; then
  pass "a version from before signing is refused with the reason, and the installed app stays"
else
  fail "a version from before signing was not refused (rc $RC)"; show
fi

r=$(machine checksum); accept_signature "$r"
# The zip is whole and the published checksum is another file's, so nothing but
# the comparison can refuse it.
release 9.9.8
printf '%064d  Irrlicht-9.9.8.zip\n' 0 >"$WORK/releases/9.9.8/checksums.sha256"
install "$r" "$INSTALL_SH" --version 9.9.8
if [[ $RC -ne 0 ]] && has "Checksum mismatch" && untouched "$r"; then
  pass "a download that does not match its checksum is refused and the installed app stays"
else
  fail "a download that does not match its checksum was not refused (rc $RC)"; show
fi

# ---- 2. --daemon-only --------------------------------------------------------
for v in 0.6.13 9.9.9; do
  r=$(machine "daemon-$v")
  install "$r" "$INSTALL_SH" --daemon-only --version "$v"
  if [[ $RC -ne 0 ]] && has "not signed by Irrlicht's developer" && [[ ! -e "$r/home/.local/bin/irrlichd" ]]; then
    pass "daemon $v: a foreign signature is refused"
  else
    fail "daemon $v: a foreign signature was not refused (rc $RC)"; show
  fi
done
for v in 0.6.9 0.6.12; do
  r=$(machine "daemon-$v")
  install "$r" "$INSTALL_SH" --daemon-only --version "$v"
  if [[ $RC -eq 0 ]] && has "is not signed by its developer" && [[ -x "$r/home/.local/bin/irrlichd" ]]; then
    pass "daemon $v: from before its signature, installed with a warning"
  else
    fail "daemon $v: from before its signature, not installed with a warning (rc $RC)"; show
  fi
done
r=$(machine daemon-signed); accept_signature "$r"
install "$r" "$INSTALL_SH" --daemon-only --version 9.9.9
if [[ $RC -eq 0 ]] && ! has "not signed" && [[ -x "$r/home/.local/bin/irrlichd" ]] &&
   grep -q '^codesign .*"93Y3GMJAMV" and identifier "irrlichd"' "$r/calls"; then
  pass "daemon: a signed one is installed without a warning"
else
  fail "daemon: a signed one was not installed without a warning (rc $RC)"; show
fi

# ---- 3. the checks above can fail --------------------------------------------
# Each mutation takes one protection out of the installer. The case it protects
# must then let the bad download through; if it does not, that case proves
# nothing.
# mutate <name> <sed expression>: writes $WORK/<name>.sh.
mutate() {
  sed "$2" "$INSTALL_SH" >"$WORK/$1.sh" || die "sed"
  cmp -s "$INSTALL_SH" "$WORK/$1.sh" && die "mutation $1 changed nothing: its line is gone from the installer"
  precondition "$WORK/$1.sh" || die "mutation $1 would touch the real app"
}
mutate no-signature '/^signed_by_irrlicht() {$/a\
    return 0
'
r=$(machine mutant-signature)
install "$r" "$WORK/no-signature.sh" --version 9.9.9
if [[ $RC -eq 0 ]] && ! untouched "$r"; then
  pass "without the signature check the foreign app gets in, so the case above tests the check"
else
  fail "without the signature check the foreign app was still refused (rc $RC)"; show
fi
mutate no-checksum 's/^sha256_verify() {$/sha256_verify() { return 0/'
r=$(machine mutant-checksum); accept_signature "$r"
install "$r" "$WORK/no-checksum.sh" --version 9.9.8
if [[ $RC -eq 0 ]] && ! untouched "$r"; then
  pass "without the checksum check the download gets in, so the case above tests the check"
else
  fail "without the checksum check the download was still refused (rc $RC)"; show
fi

echo
if [[ $fails -eq 0 ]]; then echo "ALL PASS"; else echo "$fails FAILED"; exit 1; fi

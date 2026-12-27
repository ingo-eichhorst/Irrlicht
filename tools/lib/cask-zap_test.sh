#!/usr/bin/env bash
# cask-zap_test.sh — how the Homebrew cask takes Irrlicht's entries out of the
# coding agents' settings: in `zap` only, with a bounded wait, and without
# failing when the app is gone.
#
# The shell in the cask's zap stanza is cut out of the file and executed. What
# this cannot show is what Homebrew does with the stanzas. That was tried by
# hand on 2026-12-27 with Homebrew 7.0.22, the signed v0.6.11 and v0.6.12 apps
# and a renamed copy of this cask: `brew upgrade` and a plain `brew uninstall`
# ran nothing, `brew uninstall --zap` removed a hook entry, and an
# `uninstall script:` ran on an upgrade, which is why rule 1 exists.
set -uo pipefail
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE

NAME=cask-zap_test
cd "$(dirname "$0")/../.." || { echo "FAIL: cannot cd to the repo root" >&2; exit 1; }
CASK=tools/homebrew-tap/Casks/irrlicht.rb
fails=0
pass() { printf 'PASS: %s\n' "$1"; }
fail() { printf 'FAIL: %s\n' "$1"; fails=$((fails + 1)); }
die() { echo "FAIL: $NAME — $1" >&2; exit 1; }
WORK=$(mktemp -d) || die "mktemp"
trap 'rm -rf "$WORK"' EXIT

# ---- 1. nothing cleans up on an upgrade --------------------------------------
# upgrade_safe <cask>: the uninstall stanza, which Homebrew also runs on every
# upgrade, quits the app and does nothing else. No uninstall_* block either.
upgrade_safe() {
  local n
  n=$(grep -cE '^ *uninstall(_preflight|_postflight)?(_steps)?\b' "$1")
  [[ "$n" == 1 ]] && grep -qx '  uninstall quit: "io.irrlicht.app"' "$1"
}
if upgrade_safe "$CASK"; then pass "the uninstall stanza only quits the app"; else fail "the uninstall stanza does more than quit the app; Homebrew runs it on every upgrade"; fi

sed 's|^  uninstall quit: "io.irrlicht.app"$|  uninstall quit: "io.irrlicht.app", script: { executable: "irrlichd", args: ["--uninstall-hooks"] }|' "$CASK" >"$WORK/script.rb"
awk '{ print } /^  uninstall quit:/ { print "  uninstall_preflight do\n    system_command \"irrlichd\", args: [\"--uninstall-hooks\"]\n  end" }' "$CASK" >"$WORK/block.rb"
for m in script block; do
  cmp -s "$CASK" "$WORK/$m.rb" && die "mutation $m changed nothing"
  if upgrade_safe "$WORK/$m.rb"; then fail "a clean-up in the uninstall $m goes unnoticed"; else pass "a clean-up in the uninstall $m is noticed"; fi
done

# ---- 2. what zap runs --------------------------------------------------------
awk '/<<~SH/ { on = 1; next } on && /^ *SH$/ { exit } on' "$CASK" >"$WORK/zap.sh"
grep -q -- '--uninstall-hooks' "$WORK/zap.sh" || die "found no zap script with --uninstall-hooks in $CASK"
grep -q '#{' "$WORK/zap.sh" && die "the zap script interpolates Ruby, so this test would not run what Homebrew runs"
grep -q '"$waited" -ge 30' "$WORK/zap.sh" || die "the zap script's 30 s limit is gone, so the hang below could not be shortened"
sed 's/"$waited" -ge 30/"$waited" -ge 1/' "$WORK/zap.sh" >"$WORK/zap-short.sh"
stub() { printf '#!/bin/sh\necho "$*" >>"%s/calls"\n%s\n' "$WORK" "$1" >"$WORK/irrlichd"; chmod +x "$WORK/irrlichd"; }
# zap <script> <program>: sets OUT, RC and TOOK.
zap() {
  : >"$WORK/calls"
  local start=$SECONDS
  OUT=$(/bin/sh -c "$(cat "$1")" irrlicht-zap "$2" 2>&1); RC=$?
  TOOK=$((SECONDS - start))
}

stub 'echo swept'
zap "$WORK/zap.sh" "$WORK/irrlichd"
if [[ $RC -eq 0 && "$(tr '\n' ' ' <"$WORK/calls")" == "--uninstall-hooks --uninstall-task-eta " ]]; then
  pass "zap takes out the hooks, then the CLAUDE.md block"
else
  fail "zap did not run irrlichd once for the hooks and once for the CLAUDE.md block (rc $RC): calls [$(cat "$WORK/calls")] output [$OUT]"
fi

zap "$WORK/zap.sh" "$WORK/no-such-irrlichd"
if [[ $RC -eq 0 && -z "$OUT" ]]; then pass "zap passes when the app is already gone"; else fail "zap fails when the app is already gone (rc $RC): $OUT"; fi

# macOS holds a program back until its app is approved. sleep stands in for it.
stub 'exec sleep 20'
zap "$WORK/zap-short.sh" "$WORK/irrlichd"
if [[ $RC -eq 0 && "$OUT" == *"did not finish"* && $TOOK -lt 10 && "$(wc -l <"$WORK/calls")" -eq 1 ]]; then
  pass "zap stops a program that does not finish, and says so"
else
  fail "zap waited for a program that does not finish (rc $RC, $TOOK s): $OUT"
fi

echo
if [[ $fails -eq 0 ]]; then echo "ALL PASS"; else echo "$fails FAILED"; exit 1; fi

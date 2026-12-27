#!/usr/bin/env bash
# fuzz.sh — run every Go fuzz target of a module for a bounded time each.
#
#   tools/fuzz.sh [seconds per target, default 60] [module directory, default core]
#
# The targets are found, not listed, so a new one runs without an entry here.
# `go test -fuzz` takes one target of one package at a time, hence the loop. The
# seeds of every target run in the normal `go test ./core/...` too; what this
# adds is mutating them. .github/workflows/fuzz.yml runs it every night.
#
# Exit 0: every target ran and found nothing. Exit 1: a target failed, or there
# was nothing to run. A failing input is left under testdata/fuzz/ in the
# target's package; commit it with the fix, and `go test` replays it from then
# on.
set -uo pipefail

seconds=${1:-60}
[[ "$seconds" =~ ^[1-9][0-9]*$ ]] || { echo "fuzz: '$seconds' is not a number of seconds" >&2; exit 1; }
cd "$(dirname "$0")/.." || exit 1
cd "${2:-core}" || exit 1

# `go test -list` prints a package's targets, then an "ok <package>" line.
listing=$(go test -list '^Fuzz' ./... 2>&1) || { printf '%s\n' "$listing" >&2; echo "fuzz: could not list the targets, so nothing ran" >&2; exit 1; }
targets=$(printf '%s\n' "$listing" | awk '/^Fuzz/ { found[++n] = $1; next } $1 == "ok" { for (i = 1; i <= n; i++) print $2, found[i]; n = 0 }')
[[ -n "$targets" ]] || { echo "fuzz: found no fuzz target in $PWD, so nothing ran" >&2; exit 1; }

ran=0
failed=()
while read -r package target; do
  echo "== $target ($package), ${seconds}s"
  # Minimizing an input that only reached new code may take a minute each by
  # default, in which nothing new is tried.
  if go test "$package" -run '^$' -fuzz "^$target\$" -fuzztime "${seconds}s" -fuzzminimizetime 5s </dev/null; then
    ran=$((ran + 1))
  else
    failed+=("$target ($package)")
  fi
done <<<"$targets"

echo
if [[ ${#failed[@]} -gt 0 ]]; then
  echo "fuzz: $ran target(s) found nothing, ${#failed[@]} failed:"
  printf '  %s\n' "${failed[@]}"
  exit 1
fi
echo "fuzz: $ran target(s) ran for ${seconds}s each and found nothing"

#!/usr/bin/env bash
# bash-operand-error.sh — recognise bash's complaint about `[ x -gt 1 ]`.
#
# `[` prints it, evaluates FALSE and lets the script go on, which is how a
# status read wrongly turns into a pass. A test that looks for one bash's
# wording is red under the other, and one that requires its ABSENCE can never
# go red there. Both wordings below were read off the shells themselves:
#
#   bash 3.2.57 (macOS /bin/bash)   [: x: integer expression expected
#   bash 5.3.20 (Homebrew)          [: x: integer expected
#
# Homebrew's bash translates it (de_DE: "Ganzzahl erwartet"), so run the shell
# whose output is judged here under LC_ALL=C.
#
# Sourced, not executed. bash-operand-error_test.sh asks every bash on the
# host, so a third wording fails there by name.
set -uo pipefail

# bash_operand_error <text> — 0 when text carries the complaint, 1 when not.
bash_operand_error() {
  case "$1" in
    *'integer expression expected'* | *'integer expected'*) return 0 ;;
    *) ;; # no complaint, answered below
  esac
  return 1
}

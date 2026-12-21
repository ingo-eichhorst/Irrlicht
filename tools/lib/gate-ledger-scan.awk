# gate-ledger-scan.awk — validate a pass ledger (tools/lib/gate-ledger.sh,
# #2238) and, by GL_MODE, look a key up in it or print the records a new pass
# keeps. Run by _gate_ledger_scan; kept out of the .sh so the shell-library
# tripwires (shell-lib-errexit_test.sh) see only shell functions there.
#
# Exit: 0 hit (lookup: prints passed-at) or kept lines printed (keep);
# 1 miss; 3 malformed, with the reason printed. Any malformed line fails the
# whole file: one torn line is reason enough to distrust the rest.
function ishash(s) { return (length(s) == 40 || length(s) == 64) && s ~ /^[0-9a-f]+$/ }
function class(s) { return s == "full" ? "full" : "changed" }
BEGIN { mode = ENVIRON["GL_MODE"]; hit = ""; bad = "" }
NR == 1 { if ($0 != ENVIRON["GL_HEADER"]) { bad = "line 1 is not the v1 header"; exit } next }
NR == 2 { if ($0 != ENVIRON["GL_COLUMNS"]) { bad = "line 2 is not the column line"; exit } next }
{
  if (NF != 6) { bad = "line " NR " has " NF " fields, not 6"; exit }
  if ($1 == "") { bad = "line " NR " has an empty id"; exit }
  if ($2 != "full" && $2 !~ /^changed:[0-9a-f]+$/) { bad = "line " NR " has scope \"" $2 "\""; exit }
  if ($3 != "strict" && $3 != "any") { bad = "line " NR " has strictness \"" $3 "\""; exit }
  if (!ishash($4) || !ishash($5)) { bad = "line " NR " has a malformed digest"; exit }
  if ($6 !~ /^[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z$/) { bad = "line " NR " has a malformed timestamp"; exit }
  if (mode == "lookup") {
    if ($1 == ENVIRON["GL_ID"] && $2 == ENVIRON["GL_SCOPE"] && $3 == ENVIRON["GL_STRICT"] &&
        $4 == ENVIRON["GL_INPUT"] && $5 == ENVIRON["GL_TC"]) hit = $6
  } else if (!($1 == ENVIRON["GL_ID"] && $3 == ENVIRON["GL_STRICT"] && class($2) == class(ENVIRON["GL_SCOPE"]))) {
    kept[++nk] = $0
  }
}
END {
  if (bad == "" && NR < 2) bad = "the file has no v1 header"
  if (bad != "") { print bad; exit 3 }
  if (mode == "lookup") { if (hit != "") { print hit; exit 0 } exit 1 }
  for (i = 1; i <= nk; i++) print kept[i]
  exit 0
}

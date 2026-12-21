# gate-ledger-tokens.awk — the candidate paths for every path-like token on
# a file's non-comment lines (tools/lib/gate-ledger.sh's
# gate_ledger_suite_inputs, #2238). Prints `P<TAB><path>` per candidate and
# `G<TAB><path><TAB><0|1>` per Go package pattern candidate (1 = `/...`).
# Existence is checked by the caller. GL_FDIR is the scanned file's directory.
function norm(p,   n, i, parts, out, k, s, r) {
  n = split(p, parts, "/"); k = 0
  for (i = 1; i <= n; i++) {
    s = parts[i]
    if (s == "" || s == ".") continue
    if (s == "..") { if (k == 0) return ""; k--; continue }
    out[++k] = s
  }
  if (k == 0) return ""
  r = out[1]
  for (i = 2; i <= k; i++) r = r "/" out[i]
  return r
}
function cand(t, go, rec,   b, c, i, bases) {
  bases[1] = ""; bases[2] = ENVIRON["GL_FDIR"] "/"; bases[3] = "tools/lib/"; bases[4] = "tools/"
  for (i = 1; i <= 4; i++) {
    c = norm(bases[i] t)
    if (c == "" || (("P" c) in seen)) continue
    seen["P" c] = 1
    print "P\t" c
    if (go) print "G\t" c "\t" rec
  }
}
function handle(tok,   go, rec, rest) {
  go = (tok ~ /^\.\//); rec = 0
  if (tok ~ /\/\.\.\.$/) { go = 1; rec = 1; tok = substr(tok, 1, length(tok) - 4) }
  sub(/^\/+/, "", tok); sub(/\/+$/, "", tok)
  if (tok !~ /[A-Za-z0-9]/) return
  # `$DIR/x`, `$REPO_ROOT/x`: the first segment is a variable, so only the
  # rest is a path. Resolving the whole token would let `DIR/../..` cancel
  # into a real directory.
  if (tok !~ /^[A-Z_][A-Z0-9_]*\//) cand(tok, go, rec)
  if (index(tok, "/") > 0) {
    rest = substr(tok, index(tok, "/") + 1)
    if (rest ~ /[A-Za-z0-9]/) cand(rest, go, rec)
  }
}
/^[[:space:]]*#/ { next }
{
  line = $0
  while (match(line, /[A-Za-z0-9_.@+-]*\/[A-Za-z0-9_.@+\/-]*|[A-Za-z0-9_.@+-]+\.(sh|go|swift|js|mjs|cjs|json|jsonl|yml|yaml|py|txt|md|css|html|tsv|sql)/)) {
    handle(substr(line, RSTART, RLENGTH))
    line = substr(line, RSTART + RLENGTH)
  }
}

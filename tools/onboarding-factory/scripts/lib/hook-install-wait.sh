#!/usr/bin/env bash
# hook-install-wait.sh — do not launch the agent CLI until the recording
# daemon has finished INSTALLING that adapter's hooks.
#
# THE RACE. spawn_record_daemon returns as soon as the daemon's unix socket
# exists. The socket is bound before the permission service has run its
# grant-all Apply closures, so for a few seconds the daemon is up and the
# adapter's hook config has not been written yet. run-cell.sh then launches the
# CLI immediately — and every agent CLI here reads its hook config ONCE, at
# startup. The recording that comes back is a real, complete, healthy-looking
# recording of a session with no hooks in it.
#
# Measured on this machine (#1735, mistral-vibe 2-1_basic-turn): the run
# completed with driver_exit_reason=ok and completeness=complete, the daemon
# recorded 11 events for the session, `of validate` would have accepted it —
# and there was not a single hook_received event anywhere in the raw capture,
# because $VIBE_HOME/hooks.toml appeared about four seconds after vibe had
# already read it. Promoting that fixture would have frozen "mistral-vibe
# reports no hooks" as catalog truth.
#
# This is the same rule #1449 wrote into ir:exec's verification stage: a readiness
# signal narrower than the thing under test fires BEFORE the consent effects
# run, so a deliberately broken binary comes back green.
#
# WHAT IT WAITS ON, and why not a sleep. `sleep 5` would have fixed today's
# symptom and observed nothing — per docs/testing-philosophy.md, a fixture that
# waits by sleeping has not observed what it waits for. So it polls for the
# files themselves: the managed-file snapshot has already asked the daemon which
# files it manages and recorded, per path, whether it existed BEFORE the daemon
# started (lib/managed-file-snapshot.sh writes that manifest). A declared path
# that was `absent` and is expected to be written by this adapter's install is
# exactly the observable "the install has landed".
#
# WHAT IT CANNOT SEE, said out loud rather than left to be discovered. The
# manifest is a flat list of paths with no adapter attribution, so this can only
# select an adapter's own files when that adapter has a rig-home row
# (lib/agent-home.sh) and the operator exported it — then its files are the ones
# under $VAR. With no isolated home there is nothing to select on, and it says
# so and waits for nothing rather than reporting a check it did not perform.
#
# THE ESCAPE HATCH for the adapters that structurally cannot have a row —
# opencode (two XDG variables) and gemini-cli (no override at all) — is
# HOOK_INSTALL_WAIT_PATHS: the operator names the path, and it is checked
# against the daemon's own manifest before it is polled. See the knob below.
#
# Usage — after spawn_record_daemon, before the driver runs:
#   source "$SCRIPT_DIR/lib/hook-install-wait.sh"
#   wait_for_hook_install "$ADAPTER" "$STAGING" "$ONBOARD_BIND" || exit 1

# shellcheck source-path=SCRIPTDIR
# shellcheck source=adapter-slug.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/adapter-slug.sh"

# Poll knobs, read at call time; the defaults ARE the production timings and are
# overridable only so the unit tests need not spend them in real seconds.
# 60 × 0.5s = 30s, generously above the ~4s observed for a vibe install.
HOOK_INSTALL_WAIT_TICKS="${HOOK_INSTALL_WAIT_TICKS:-60}"
HOOK_INSTALL_WAIT_TICK_S="${HOOK_INSTALL_WAIT_TICK_S:-0.5}"

# HOOK_INSTALL_WAIT_PATHS — the operator naming, absolutely, the file(s) this
# run's install must create before the CLI may be launched. Colon- or
# newline-separated; unset for every ordinary run.
#
# WHY IT EXISTS. The prefix selection below can only speak for a column that
# has a rig-home row, and some hooks-declaring columns do not have one
# (agent-home.sh's NOT IN THE TABLE section: gemini-cli has no override at all;
# the opencode 1.x column is exempt by choice — the opencode-v2 column has the
# multi-variable row, #2109). For those, this file's
# honest answer has been "NOT waiting" — which leaves exactly the #1735 race it
# was written to remove. An operator who KNOWS the path — because they set the
# variable that moves it, or because it is simply the home default — can name
# it, and then the same poll runs.
#
# It is not a bypass, and the check it adds is stronger than the one it stands
# in for: every named path must appear in the daemon's own managed-file
# manifest. So a typo, a stale path, or — the case this was written for — an
# XDG_CONFIG_HOME the operator exported after the daemon had already resolved
# its config dir somewhere else is REFUSED here, rather than becoming a poll
# that watches a file nothing will ever write. That is the daemon/CLI
# disagreement agent-home.sh's header is about, caught before the credits are
# spent instead of after.
HOOK_INSTALL_WAIT_PATHS="${HOOK_INSTALL_WAIT_PATHS:-}"

# hook_install_explicit_paths prints one path per line from
# HOOK_INSTALL_WAIT_PATHS, splitting on both ':' and newline and dropping empty
# fields. Nothing is validated here — the caller does that, so that a refusal
# can name which path and why.
hook_install_explicit_paths() {
  local raw="${HOOK_INSTALL_WAIT_PATHS:-}" p
  [[ -n "$raw" ]] || return 0
  # The trailing newline on the printf is load-bearing: `read` returns non-zero
  # on a final line that has none, and a `while read` loop exits BEFORE running
  # its body on that line — so a single unterminated path would split to
  # nothing, the caller would see an empty list, and the run would silently
  # take the "not waiting" arm the operator had just asked it not to take.
  while IFS= read -r p; do
    [[ -n "$p" ]] && printf '%s\n' "$p"
  done < <(printf '%s\n' "$raw" | tr ':\n' '\n\n')
  return 0
}

# hook_install_manifest_has <staging> <path> reports whether the daemon's
# managed-file manifest declares <path> at all, in any state. This is what
# turns an operator-supplied path from an assertion into a checked one.
hook_install_manifest_has() {
  local staging="$1" want="$2"
  local manifest="$staging/managed-file-backup/manifest"
  [[ -f "$manifest" ]] || return 1
  awk -F'\t' -v w="$want" '$3 == w { found = 1; exit } END { exit !found }' "$manifest"
}

# hook_install_pending_paths <staging> <home-prefix> prints every path the
# snapshot manifest recorded as `absent` that lives under home-prefix and does
# not exist yet. Empty output means nothing is outstanding.
hook_install_pending_paths() {
  local staging="$1" prefix="$2"
  local manifest="$staging/managed-file-backup/manifest"
  [[ -f "$manifest" ]] || return 0
  # The manifest's middle field is a backup-slot number nothing here needs, so
  # it is projected away rather than read into a variable that would then be
  # unused — which is both a shellcheck SC2034 and a Sonar shelldre:S1481, and
  # a disable comment for each is worse than not creating the variable.
  local state path
  while IFS=$'\t' read -r state path; do
    [[ "$state" == "absent" ]] || continue
    [[ "$path" == "$prefix"/* ]] || continue
    [[ -e "$path" ]] && continue
    printf '%s\n' "$path"
  done < <(awk -F'\t' '{ print $1 "\t" $3 }' "$manifest")
  return 0
}

# hook_install_declared_under <staging> <home-prefix> counts the manifest rows
# under home-prefix, in ANY state. It is the vacuity guard, kept separate from
# the verdict so "this adapter declares no files here" cannot be confused with
# "everything this adapter declares has arrived" — the two produce identical
# empty pending lists and mean opposite things.
hook_install_declared_under() {
  local staging="$1" prefix="$2"
  local manifest="$staging/managed-file-backup/manifest"
  [[ -f "$manifest" ]] || { printf '0\n'; return 0; }
  awk -F'\t' -v p="$prefix/" 'substr($3, 1, length(p)) == p { n++ } END { print n + 0 }' "$manifest"
  return 0
}

# hook_install_has_none <adapter> <bind-addr> succeeds only when the daemon
# lists this adapter's permissions and none of them is `hooks`: then nothing is
# ever installed for it. The manifest cannot say so, because a home can be
# shared — KIRO_HOME is kiro-ide's, which has no hooks, and kiro-cli's, whose
# files under it would be waited for in vain (#2192). No answer is not a yes.
hook_install_has_none() {
  local bind="${2:-}" name
  local filter='any(.agents[]; .name == $a and (.permissions | length > 0 and all(.[]; .key != "hooks")))'
  [[ -n "$bind" ]] || return 1
  name="$(adapter_slug_to_daemon_name "$1")"
  curl -fsS --max-time 2 "http://$bind/api/v1/permissions" 2>/dev/null | jq -e --arg a "$name" "$filter" >/dev/null 2>&1 # NOSONAR (shell:S5332) — loopback-only daemon API, no TLS listener exists
}

# wait_for_hook_install <adapter> <staging> [<bind-addr>] blocks until every
# managed file this adapter's install is expected to create exists, or the
# deadline passes. Returns non-zero only in the case that is certain to produce
# a lying fixture: files were expected, they never arrived, and the daemon does
# not name a refusal that explains it.
wait_for_hook_install() {
  local adapter="${1:-}" staging="${2:-}" bind="${3:-}"
  local var prefix prefixes="" declared pending waited=0 n
  local explicit="" p subject=""

  if [[ -z "$adapter" || -z "$staging" ]]; then
    echo "hook-install-wait: usage: wait_for_hook_install <adapter> <staging> [<bind-addr>]" >&2
    return 1
  fi

  explicit="$(hook_install_explicit_paths)"
  if [[ -n "$explicit" ]]; then
    # Validated BEFORE the poll, and every failure here is a refusal rather
    # than a fallback: an operator who named a path has asked for this run to
    # be gated on it, and quietly polling something else — or nothing — is the
    # outcome this whole file exists to prevent.
    declared=0
    while IFS= read -r p; do
      [[ -n "$p" ]] || continue
      if [[ "$p" != /* ]]; then
        echo "hook-install-wait: HOOK_INSTALL_WAIT_PATHS must name absolute paths (got '$p')" >&2
        return 1
      fi
      if ! hook_install_manifest_has "$staging" "$p"; then
        echo "hook-install-wait: $adapter — the daemon does not declare $p as a managed file." >&2
        echo "hook-install-wait:   Nothing will ever create it, so waiting for it would hang and then lie." >&2
        echo "hook-install-wait:   The usual cause is that the daemon resolved this adapter's config" >&2
        echo "hook-install-wait:   directory somewhere else than you did — check that the home/XDG" >&2
        echo "hook-install-wait:   variable was exported BEFORE the daemon was spawned." >&2
        return 1
      fi
      declared=$((declared + 1))
    done <<< "$explicit"
    subject="the $declared operator-named path(s)"
  elif hook_install_has_none "$adapter" "$bind"; then
    echo "hook-install-wait: $adapter — the daemon declares no hooks permission for it: nothing is installed, nothing to wait for."
    return 0
  else
    # Every home the DAEMON reads for this column (agent_home_daemon_vars): one
    # for most rows; XDG_CONFIG_HOME and XDG_DATA_HOME for opencode-v2's
    # (#2109), whose plugin lands under the first. A driver-only variable is
    # no place a hook install writes, so it is not polled.
    #
    # An XDG base directory is SHARED by definition — every XDG application
    # keeps its files in <base>/<app> — so polling the whole base waits on
    # other tools' managed files too. Measured on the first opencode-v2 run:
    # the manifest held $XDG_CONFIG_HOME/kitty/kitty.conf (the kitty terminal
    # integration, absent and never written by an opencode recording), and the
    # wait refused a run whose plugin had arrived. Under an XDG base the
    # prefix is therefore the adapter's own subdirectory, named — as opencode
    # names it, join(XDG_CONFIG_HOME, "opencode") — after the daemon adapter.
    while IFS= read -r var; do
      [[ -n "$var" && -n "${!var:-}" ]] || continue
      case "$var" in
        XDG_*_HOME) prefix="${!var}/$(adapter_slug_to_daemon_name "$adapter")" ;;
        *) prefix="${!var}" ;;
      esac
      prefixes+="${prefixes:+$'\n'}$prefix"
    done < <(agent_home_daemon_vars "$adapter")
    if [[ -z "$prefixes" ]]; then
      echo "hook-install-wait: $adapter — no isolated home is exported, so this adapter's managed files"
      echo "hook-install-wait:   cannot be told from every other adapter's in the manifest. NOT waiting;"
      echo "hook-install-wait:   if the CLI reads its hook config at startup, this run can race the install."
      echo "hook-install-wait:   Set HOOK_INSTALL_WAIT_PATHS=<absolute path> to gate the run on it anyway."
      return 0
    fi

    declared=0
    while IFS= read -r prefix; do
      n="$(hook_install_declared_under "$staging" "$prefix")"
      declared=$((declared + n))
    done <<< "$prefixes"
    if [[ "$declared" == "0" ]]; then
      echo "hook-install-wait: $adapter — the daemon declares no managed file under $(printf '%s' "$prefixes" | tr '\n' ' ');"
      echo "hook-install-wait:   there is nothing to wait for and nothing was checked."
      return 0
    fi
    subject="all $declared managed file(s) under $(printf '%s' "$prefixes" | tr '\n' ' ' | sed 's/ $//')"
  fi

  while (( waited < HOOK_INSTALL_WAIT_TICKS )); do
    if [[ -n "$explicit" ]]; then
      pending=""
      while IFS= read -r p; do
        [[ -n "$p" && ! -e "$p" ]] && pending+="${pending:+$'\n'}$p"
      done <<< "$explicit"
    else
      pending=""
      while IFS= read -r prefix; do
        n="$(hook_install_pending_paths "$staging" "$prefix")"
        [[ -n "$n" ]] && pending+="${pending:+$'\n'}$n"
      done <<< "$prefixes"
    fi
    if [[ -z "$pending" ]]; then
      echo "hook-install-wait: $adapter — $subject are present after $(awk -v w="$waited" -v t="$HOOK_INSTALL_WAIT_TICK_S" 'BEGIN{printf "%.1f", w*t}')s"
      return 0
    fi
    waited=$((waited + 1))
    sleep "$HOOK_INSTALL_WAIT_TICK_S"
  done

  echo "hook-install-wait: $adapter — these declared files never appeared:" >&2
  printf 'hook-install-wait:   %s\n' $pending >&2
  # A refusal the daemon can name is a different failure from a silent one, and
  # only the silent one is this lib's business. Printing it here is what stops
  # the operator debugging the wait instead of the version floor / auth error
  # that actually stopped the install (#1362, #1365).
  #
  # $bind is a loopback host:port for a daemon this rig started itself, and the
  # daemon's local API is plain HTTP by design — there is no TLS listener to
  # point at instead. shell:S5332 cannot resolve the variable to see that, so
  # it is annotated, exactly as run-cell.sh's own permissions fetch is.
  #
  # The FILTER IS A VARIABLE so the curl stays ONE PHYSICAL LINE. That is not
  # style: a NOSONAR annotation suppresses only the line it sits on, so a call
  # split across a continuation carries the finding on the first line while the
  # annotation rides the second. This file's first draft did exactly that and
  # turned SonarCloud's security rating red — which is this lib's own
  # half-wired-lever failure reproduced inside the fix for it. run-cell.sh
  # carries the identical note above the fetch it learned it from.
  if [[ -n "$bind" ]]; then
    local reasons_filter='[(.unapplied_grants // [])[] | select(.agent == $a) | "\(.key): \(.reason)"] | join("; ")'
    local reasons
    # .agent is the daemon's adapter name, not the column slug (#2109).
    reasons="$(curl -fsS --max-time 2 "http://$bind/api/v1/permissions" 2>/dev/null | jq -r --arg a "$(adapter_slug_to_daemon_name "$adapter")" "$reasons_filter" 2>/dev/null || true)" # NOSONAR (shell:S5332) — loopback-only daemon API, no TLS listener exists
    if [[ -n "$reasons" ]]; then
      echo "hook-install-wait:   the daemon names a refusal: $reasons" >&2 # NOSONAR (shell:S5332) — echoes the loopback response above
    else
      echo "hook-install-wait:   the daemon names NO refusal, so the install neither ran nor failed loudly." >&2
    fi
  fi
  echo "hook-install-wait: refusing to drive $adapter — the CLI reads its hook config at startup, so this" >&2
  echo "hook-install-wait:   run would record a healthy-looking fixture with no hook events in it." >&2
  return 1
}

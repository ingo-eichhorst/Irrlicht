# Irrlicht usage — a herdr plugin

One herdr plugin action, `usage`. Invoke it for a pane and it prints the token, cost and
rate-limit usage of the agent sessions running in that pane, or of the one that has just
ended there, as one JSON document in
[Factory](https://github.com/ingo-eichhorst/factory)'s usage schema 1
(`crates/factory-agents/src/usage.rs`).

```sh
herdr plugin install ingo-eichhorst/Irrlicht/platforms/herdr/irrlicht-usage
```

Irrlicht does not install the plugin or touch herdr's configuration.

## Requirements

- **macOS** with the Irrlicht app running and `irrlicht-ls` installed (Irrlicht's
  settings, or the `.pkg` installer, links it into `/usr/local/bin`). The action finds it
  on `PATH`, then in `/usr/local/bin`, `/opt/homebrew/bin` and the app bundle. Set
  `IRRLICHT_LS` in herdr's environment to use a specific build.
- **herdr 0.8.0 or later.**
- **Irrlicht's "Terminal focus" permission** (launcher capture). Irrlicht learns which herdr
  pane a session runs in from that capture. Without it no session carries a pane, and the
  action lists no session for any pane.

## Which pane

herdr passes the pane the action is invoked for as `HERDR_PANE_ID`. Over herdr's socket
API, that is `plugin.action.invoke` with `context.focused_pane_id`, and Factory invokes it
that way. The action never asks herdr which pane has focus. Pane ids repeat across herdr
servers, so the action also matches `HERDR_SOCKET_PATH`, which herdr 0.8.0 passes to every
plugin action.

## What it prints

- **`sessions[]`** has one entry per agent session in the pane. A subagent is listed under
  its parent's `subagents[]`, not as a separate entry.
- **`tokens`** carries cumulative input, output, cache-read and cache-write counts.
- **`cost.usd`** is an API-equivalent cost. `cost.pricing_source` says where it came from:
  `litellm@<price table date>`, `provider-reported`, or both.
- **`elapsed_seconds`** is the time between the session's first and last observed event.
- **`rate_limit`** is the provider's own quota windows, when Irrlicht has seen any.

When Irrlicht cannot vouch for a number, the number is `null`, never `0`. The reason goes
under `unavailable`, keyed by the field's dotted path. For example:

- a model with no known price leaves `cost.usd` null;
- an agent whose turns report only a cost leaves `tokens.*` null;
- an agent adapter that has not declared which token types it counts leaves all its token
  counts null;
- a parent whose adapter has not established that its counts exclude its subagents leaves
  its own counts null.

## Sessions that have ended

A session is often asked for just after its agent's process has ended. Irrlicht therefore
keeps the last figures of a session that ended in a herdr pane for **10 minutes**, also
across a restart of its daemon.

- Such an entry has **`ended_at`**, the time Irrlicht saw the session end. The entry of a
  running session has no such field. `rate_limit` is `null`, because it is not kept.
- It is listed only while no other session runs in the pane. Once another one was listed
  there, the ended session does not come back, so its usage cannot be taken for new usage
  of the next agent in the pane.
- A session that ended while Irrlicht was not running is not kept.

## When no session is listed

`"sessions": []` comes with the reason, in `unavailable.sessions` at the top level of the
document:

- **Irrlicht knows of no agent session in this pane.** None ran there, or Irrlicht could not
  tell that it did: a process that ends about a second after it started can be gone before
  Irrlicht has found its pane. If another pi is open in the same directory, Irrlicht can
  then take the short one's session for that pi's, and list it in that pi's pane instead.
- **The last session in this pane ended at a given time,** more than 10 minutes ago.
  Irrlicht remembers that for a day.

## Subagents that have finished

The daemon removes a subagent's session once it is done, but it keeps that subagent's final
usage (tokens, cost and pricing source), and `subagents[]` still lists it.

- **Lifetime of the record:** it lasts as long as its root session is in Irrlicht's session list.
- **Root that is gone:** the records are kept for 7 more days, so a resumed session
  (`claude --continue`) still finds them.
- **Failed write:** the record is still served, but only until the daemon restarts. The daemon
  logs the failure.

## The same numbers on the pane

With its "Show session state on Herdr panes" permission, Irrlicht also writes the state,
cost, tokens and quota of a session to the pane, as tokens whose names begin with `irr_`
([list](https://irrlicht.io/docs/configuration.html#herdr)). They follow the rules of this
action: a number it would print as `null` is missing there. They are rounded and carry no
reasons, so use this action when you need the exact numbers. This plugin is not needed for
the tokens, and the permission is not needed for this plugin.

## When it fails

If Irrlicht's daemon is unreachable or answers badly, the action exits non-zero with one
line on stderr and prints nothing. It also does this when the pane id matches sessions on
two herdr servers and no socket path tells them apart.

An `irrlicht-ls` from before this mode existed fails the same way, with its usage text. The
action never writes anything, and its failure is contained in herdr's plugin log.

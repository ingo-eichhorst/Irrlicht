# Irrlicht usage — a herdr plugin

Two herdr plugin actions, each of which prints one JSON document:

- **`usage`**, invoked for a pane, gives the token, cost and rate-limit usage of the agent
  sessions running in that pane, or of the one that has just ended there, in
  [Factory](https://github.com/ingo-eichhorst/factory)'s usage schema 1
  (`crates/factory-agents/src/usage.rs`).
- **`accounts`** needs no pane. It gives how full the limits of every account are, and which
  sessions used them. See [The accounts action](#the-accounts-action).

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
- **For `accounts`: Irrlicht's permission "Tell other programs how full your accounts
  are".** It is off until you grant it.
- **For `usage`: Irrlicht's "Terminal focus" permission** (launcher capture). Irrlicht learns which herdr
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
- **`account_ref`** names the account the session runs on, as `accounts` does. It is `null`
  when Irrlicht cannot confirm that account, for example after another login in the same
  home.
- **`plan_share`** is what the session used of the subscription it runs on:
  `month_percent` in percent of one month of the plan, `usd` the same at the price entered
  for the plan in Irrlicht, and `uncovered_usd` the API token cost that the share does not
  stand for. `cost.usd` stays the API-equivalent cost of the whole session. Each entry of
  `subagents[]` has its own while the subagent runs; it is not kept after that.

When Irrlicht cannot vouch for a number, the number is `null`, never `0`. The reason goes
under `unavailable`, keyed by the field's dotted path. For example:

- a model with no known price leaves `cost.usd` null;
- an agent whose turns report only a cost leaves `tokens.*` null;
- an agent adapter that has not declared which token types it counts leaves all its token
  counts null;
- a parent whose adapter has not established that its counts exclude its subagents leaves
  its own counts null;
- a Codex session with usage from before Codex wrote down how many tokens went into the
  cache leaves `tokens.cache_write`, `tokens.input` (which can hold them) and `cost.usd`
  null;
- cache writes of a model for which the price table has no write price leave `cost.usd` null.

## Sessions that have ended

A session is often asked for just after its agent's process has ended. Irrlicht therefore
keeps the last figures of a session that ended in a herdr pane for **10 minutes**, also
across a restart of its daemon.

- Such an entry has **`ended_at`**, the time Irrlicht saw the session end. The entry of a
  running session has no such field. `rate_limit`, `account_ref` and `plan_share` are
  `null`, because they are not kept.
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

## The accounts action

```sh
herdr plugin action invoke accounts --plugin irrlicht-usage
```

```json
{
  "schema": 1,
  "sampled_at": "2027-01-02T12:00:00Z",
  "accounts": [
    {
      "provider": "anthropic",
      "account_ref": "anthropic:36f6dc10ea966cde",
      "plan_type": "max",
      "source": "hook",
      "windows": [
        {
          "window_minutes": 300,
          "used_percent": 14,
          "resets_at": "2027-01-02T14:00:00Z",
          "expired": false,
          "sampled_at": "2027-01-02T11:59:00Z",
          "age_seconds": 60,
          "sessions": [
            { "session_id": "a1", "points": 9 },
            { "session_id": "b2", "parent_session_id": "a1", "points": 3 }
          ],
          "sessions_since": "2027-01-02T09:00:00Z",
          "unattributed_points": 2
        }
      ]
    }
  ]
}
```

- **`account_ref`** is the same for an account at all times and on every machine. It is a
  code made from the account's id, not the id, and never an email address.
- **`limit_scope` and `limit_id`** are there when the limits hold for a part of the plan
  only, such as one group of models. Each part is an entry of its own.
- **`source`** is how Irrlicht learned the figures: `transcript`, `hook`, `store`,
  `account_api`, `browser_backed_api` or `agent_cli`. Irrlicht asks no provider for this
  action, so the figures are as old as **`age_seconds`** says.
- **`used_percent`** is the highest value seen in the window. Once the window has ended it is
  `null` and `expired` is `true`: nothing tells how full the next one is.
- **`sessions[]`** are the sessions that used the window, each with its **`points`**, percent
  of the window. `session_id` is the one `usage` gives. A session stays listed after it has
  ended, until the window has.
- **`unattributed_points`** is what no session stands for. It includes use on other devices,
  by agents whose account Irrlicht cannot confirm, and from before `sessions_since`.

`used_percent` is always the sum of the points.

**How points are worked out.** The provider tells only how full the window is. Each time it
rises, the rise is divided among the sessions that added API token cost on that account since
the rise before, in proportion to that cost. So points are an estimate: what another device
uses between two turns of a session here is counted to that session.

**What stays unknown.** Irrlicht confirms the account of Claude Code and Codex sessions only.
For every other reading `account_ref` and `sessions` are `null`, with the reason. Several
such logins of one provider are entries of their own, told apart by when their windows reset,
so two that reset at the same time are one entry, with the higher value. An agent
that sits idle can report its last value again, which then looks fresh. An account without a
reading for 35 days is no longer listed.

## Long documents

herdr 0.8.0 keeps the first 64 KB of what an action prints. A document therefore stays below
60,000 bytes. What is left out is counted in `shortened`, at the top level:

- `accounts` leaves out the sessions with the fewest points first, and sums them up in the
  window's `left_out`. Only then it leaves out whole accounts, from the end.
- `usage` leaves out subagents first, and then sessions, both from the end.

## When it fails

`accounts` exits with 3 while its permission is not granted, and says so in its one line on
stderr.

If Irrlicht's daemon is unreachable or answers badly, the action exits non-zero with one
line on stderr and prints nothing. It also does this when the pane id matches sessions on
two herdr servers and no socket path tells them apart.

An `irrlicht-ls` from before this mode existed fails the same way, with its usage text. The
action never writes anything, and its failure is contained in herdr's plugin log.

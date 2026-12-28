# Prerequisites — kiro-ide

Maintainer-authored recipe for recording the `kiro-ide` column (#2192).
`of record prereq-check --agent kiro-ide` prints the short form from
`metadata.json`. Everything called measured was measured on 2026-12-27 and
2026-12-28 with Kiro IDE 1.7.76 on macOS arm64.

## Once, by the maintainer

1. Install Kiro IDE, in `/Applications` or `~/Applications`, and have its
   `kiro` command on PATH (Homebrew's cask does both). The driver starts the app
   that command belongs to, and `precheck.sh` reads the recorded version from it.
2. Open Kiro IDE and sign in. Nobody can do that unattended: it is a browser
   login. It lasts as long as Kiro can renew it.

`agent_preflight kiro-ide` says whether the sign-in is there
([docs/onboarding-unattended-auth.md](../../../docs/onboarding-unattended-auth.md)).

## Record

```
export IRRLICHT_ONBOARD_HOME=/tmp/irr-rec IRRLICHT_ONBOARD_BIND_ADDR=127.0.0.1:7838
export IRRLICHT_MAX_SESSION_AGE=2m
go run ./tools/onboarding-factory/cmd/of record run --agent kiro-ide --scenario basic-turn
```

`IRRLICHT_ONBOARD_HOME` has to be short (the daemon puts a unix socket in it)
and the port free. Nothing of Kiro's has to be exported or seeded.

`IRRLICHT_MAX_SESSION_AGE` keeps the recording daemon from reading every old
session of every other agent on the host first. Without it the daemon saw the
turn 5 s late, after it was over, and the run came out `suspect`; with it the
first state came 40 ms after the prompt. Read the `completeness:` line of a run
before you promote it.

`long-idle-live-session` also needs `IRRLICHT_READY_SESSION_TTL=15s`; with the
default of 30 minutes its idle window proves nothing.

Every turn costs credits of the signed-in account. The driver takes the entry
with the lowest credit factor from the app's own model menu; a one-word answer
on a 0.05x model cost 0.013 credits.

## How the driver starts Kiro

It runs the app's own binary, `Kiro.app/Contents/MacOS/Kiro`, on the run's
workspace. The full command line, with a reason for each switch, is `start_app` in
`driver-interactive.sh`; it is not repeated here.

- **Its own instance.** Kiro is single-instance per user-data-dir. With one of
  its own (`<D>`, a new `/tmp/irr-kiro.*`) it runs beside the maintainer's Kiro
  and neither notices the other. Every process of the instance carries `<D>` on
  its command line, and that is the only thing the driver goes by when it ends
  it: TERM to the main process (it quits in 0.6 to 17 s), then KILL to what is
  left. `<D>` is removed afterwards.
- **Its environment.** It gets a short list of variables and no others, so no
  token of the caller and no `KIRO_API_KEY`. `VSCODE_CLI=1` is part of that:
  without it the app runs the login shell once at start (`$SHELL -i -l -c`) and
  hands what the profile exports to its extensions; with it, it did not. Whether
  a terminal that the agent opens reads the profile is not measured.
- **The port.** With port 0 the app takes a free one and writes it to
  `<D>/DevToolsActivePort`. It listens on 127.0.0.1 only. While a run lasts, any
  program of this user can reach it.
- **The page.** `/json/list` has the workbench (a page) and the chat panel, an
  iframe with a `vscode-webview://` address. The chat is in one of the iframe's
  two execution contexts, the one with a `.ProseMirror` element. The panel is
  open at once in a new `<D>`. `chat.mjs` does the rest.
- **The end of a turn** is the `turn_end` row in the session's `messages.jsonl`.
  In 2-1's recording it came 5 ms after the answer and 0.9 s after the prompt.
  The page is never the evidence.

## What the steps do

The head of `driver-interactive.sh` lists the step types. What was measured for
them:

- **Several chats** (`start_session`, `{"session": N}`). The chat panel has one
  tab per chat and shows one chat at a time. A tab carries the session id, before
  the first prompt too, and it is the name of the chat's directory in the store.
  All chats of a window run in its one extension host, so their leases name the
  same process id.
- **Ends** (`exit_clean`, `sigkill`, `restart`). Kiro removes the lease of a chat
  when it quits. After a KILL the lease stays and names a process that is gone,
  and neither the next start nor the next quit of Kiro on that store removes it.
  A new start opens a new chat. When the user opens the killed chat again from
  the session list, Kiro first puts its own lease in place of the old one, 0.06 s
  after the click, and then ends the open turn with `turn_end` `cancelled`. It
  touches a lease that it holds every 30 s.
- **Permission.** A new `<D>` runs in the mode "Accept file changes"
  (`policyPreset: ["edit-workspace"]` in `session.json`). It lets the agent read
  and write files of the workspace unasked, and asks before a shell command. The
  driver changes nothing about it.
- **A failing model call** (`cut_network`). For a recipe with this step Kiro is
  started with `--proxy-server` pointing at `tunnel.mjs`, a proxy on 127.0.0.1
  that hands encrypted connections on and has no key to read them. The step drops
  what is open and refuses the rest. The turn then ended within 2 s with
  `turn_end` `error`, and `session.json` said `status: failed`. Nothing of the
  host's network is changed, and the account is not involved.

## What the store does not have

What a single scenario cannot show is in its cell's `metadata.json`. For the
whole column:

- **A token count**, per turn or per session: none in the transcript,
  `session.json`, the logs or `memories.db`. So `token_usage` is `untraced`.
- **A field that names the IDE once Kiro has quit.** The lease goes with the
  app. What is left is one line of the system prompt in the `session_start` row,
  `Client: Kiro IDE`; kiro-cli 3.14.0 writes `Client: Kiro CLI` there
  (`clientLineIDE` in `kirov3/attribution.go`). A recording cannot show it,
  because the prompt is replaced. No other field names the program: `agentMode`
  is the same in both, `agentType` changed between IDE versions.

## What is isolated, and what is not

| Kiro keeps | where | in a recording |
|---|---|---|
| sessions, leases, index, logs, settings | `KIRO_HOME`, default `~/.kiro` | the run's own: `run-cell.sh` sets it to `<staging>/kiro-ide-home` for the daemon and the driver |
| windows, caches, state, permission mode | user-data-dir | the run's own |
| the "recently opened" list | `~/.kiro-shared` | the run's own, by `--shared-data-dir` |
| extensions | `~/.kiro/extensions` | the run's own, by `--extensions-dir` |
| the sign-in | `~/.aws/sso/cache/kiro-auth-token.json` | **the maintainer's own file**, under the real `HOME`. Kiro reads it and renews it in place. Never copy it: a renewal in a copy leaves the other one worthless |
| one small file per workspace | `~/.kiro/workspace-roots/<hash>/.trust-migration.json` | **still written to the real home**; no switch moves it |

Signed out, the chat panel and its editor look the same, and only the model menu
is missing. That is what the driver goes by.

## What leaves the machine

The raw session stays in staging, inside `KIRO_HOME`. `run-cell.sh` has
`scrub-recording.mjs` clean the staged copy before it is graded; the head of that
file says what goes and what it refuses. `promote-recording.sh` asks it again.
Look at every file of a recording before you commit it all the same.

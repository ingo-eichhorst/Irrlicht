# Prerequisites — kiro-ide

Maintainer-authored recipe for recording the `kiro-ide` column (#2192).
`of record prereq-check --agent kiro-ide` prints the short form from
`metadata.json`. Everything called measured was measured on 2026-12-27 with
Kiro IDE 1.7.76 on macOS arm64.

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
  it: TERM to the main process (it quits in 7 to 17 s), then KILL to what is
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

## What the store has, and when

- Before the first prompt a chat has a session directory with a `session.json`
  and nothing else. `messages.jsonl` comes with the prompt already in it, so a
  session is born working and no scenario can show a `ready` before that.
- The model is in `session.json` (`modelId`), not in the transcript. A recording
  carries that file as `transcript.json`; the parser puts it back beside the
  transcript for the replay (`replaystore.go` in `kirov3`). The committed 2-1 is
  older and has none.
- The context fill is in the transcript (`session_metadata`, `contextUsage`), as a
  percentage. The size of the window is in `session.json`
  (`skillCatalogueContextWindow.tokens`), which the adapter does not read. 1-8
  and 5-2 record that gap: their verdict for the daemon is `bug`.
- There is no token count per turn or per session, in the transcript,
  `session.json`, the logs or `memories.db`: `usage_summary` has credits and a
  time. So `token_usage` is declared `untraced` for this column.
- The lease goes when Kiro quits, and 1.7.76's system prompt no longer has the
  sentence the adapter takes as its second sign of an IDE session. So a daemon
  that starts after Kiro was closed does not list its sessions; with the sentence
  put back into a copy of the same store it did. The prompt does have another
  line that names the IDE, in all ten 1.7.76 sessions looked at; it is not in a
  recording, because the prompt is replaced. Whether a session of today's kiro-cli
  can be told apart by it is not checked. No other field names the program:
  `agentMode` is the same in both, `agentType` changed between IDE versions.

## What is isolated, and what is not

| Kiro keeps | where | in a recording |
|---|---|---|
| sessions, leases, index, logs, settings | `KIRO_HOME`, default `~/.kiro` | the run's own: `run-cell.sh` sets it to `<staging>/kiro-ide-home` for the daemon and the driver |
| windows, caches, state | user-data-dir | the run's own |
| the "recently opened" list | `~/.kiro-shared` | the run's own, by `--shared-data-dir` |
| extensions | `~/.kiro/extensions` | the run's own, by `--extensions-dir` |
| the sign-in | `~/.aws/sso/cache/kiro-auth-token.json` | **the maintainer's own file**, under the real `HOME`. Kiro reads it and renews it in place. Never copy it: a renewal in a copy leaves the other one worthless |
| one small file per workspace | `~/.kiro/workspace-roots/<hash>/.trust-migration.json` | **still written to the real home**; no switch moves it |

Signed out, the chat panel and its editor look the same, and only the model menu
is missing. That is what the driver goes by.

## What leaves the machine

The raw session stays in staging, inside `KIRO_HOME`. `run-cell.sh` has
`scrub-recording.mjs` clean the staged copy, `session.json` included, before it is
graded; the head of that file says what goes and what it refuses. `promote-recording.sh` asks it again.
Look at every file of a recording before you commit it all the same.

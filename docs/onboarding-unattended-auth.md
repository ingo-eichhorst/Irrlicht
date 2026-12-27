# Unattended auth for the nightly re-verification (#2234)

The nightly (epic #2220) drives live agent cells with nobody at the keyboard. An
agent that is not logged in, or whose backing service is down, would stall in an
interactive prompt and record nothing, so each column is checked **before** its
cells run and reported `NOT RUN` by name when it fails.

The check is `agent_preflight <column>` in
[`tools/onboarding-factory/scripts/lib/agent-preflight.sh`](../tools/onboarding-factory/scripts/lib/agent-preflight.sh).

```
agent_preflight <agent>
  stdout: exactly one line, either "ok" or "not_run<TAB><reason>"
  return: 0 when it decided (either line), 2 when it could not decide
          (unknown agent, a probe that errored); the reason goes to stderr
```

## What a probe does and never does

- It never prompts and never reads a secret's value. A keychain item is probed
  by its attributes (`security find-generic-password -s <service>`, no `-w`/`-g`);
  a credential file is judged by a `jq` filter that prints one word; an env var
  is tested for being non-empty.
- Every probe that can block (`security`, `docker info`, `curl`) is bounded by
  `AGENT_PREFLIGHT_TIMEOUT` seconds (default 10); a cut-off probe comes out
  `not_run`. There is no `timeout(1)` on stock macOS, so the lib polls.
- A reason names a location as `~/…` or `$VAR/…`, never the expanded home path.
- It writes nothing, to an agent's config or anywhere else.
- "ok" means *the login or service the driver needs is present*. It does not
  mean the agent is installed (#2230), has quota, or that the account is
  entitled to the model a scenario uses.

## One row per column

The columns are the keys of `meta.min_versions` in
`replaydata/agents/scenarios.json`; `agent-preflight_test.sh` fails when the lib
and that list differ in either direction, and fails when any column comes out
`ok` on a bare host (so an arm that falls through to `ok` cannot hide).

| Column | Probe passes when | One-time setup on the nightly host | Who |
|---|---|---|---|
| codex | `$CODEX_HOME` or `~/.codex` `auth.json` parses and is non-empty | `codex login` | maintainer account |
| pi | `$PI_CODING_AGENT_DIR` or `~/.pi/agent` `auth.json` parses and is non-empty | log in to pi | maintainer account |
| claudecode | keychain item `Claude Code-credentials`, or `$CLAUDE_CONFIG_DIR`/`~/.claude/.credentials.json` | `claude` login | maintainer account. The nightly skips this column on a shared host (#2231 policy: live cells write hooks into the real `~/.claude/settings.json`); that is not an auth fact and is not decided here |
| opencode | `$XDG_DATA_HOME`/`~/.local/share` `opencode/auth.json` holds a provider | `opencode auth login` | maintainer account |
| opencode-v2 | `service.json` under `$XDG_STATE_HOME` names a live pid **and** the local model URL (default `127.0.0.1:8087/v1/models`) answers | the sandbox service (`~/.oc2sb`) must be up and the nightly must export that service's `XDG_*` values | maintainer. The probe is per column: it does not know the operator-approved service window for cells 1-2 and 3-4 (`OC2_SERVICE_WINDOW`), so those cells stay a per-cell decision for the nightly |
| hermes | `docker info` answers **and** `$HERMES_HOME`/`~/.hermes` `config.yaml` names a `provider:` **and** `.env` or `auth.json` is non-empty | **Docker is not installed on `factory`** (checked 2026-12-21 with `command -v docker`): hermes' terminal and file tools vanish without it. Install and start Docker, then `hermes setup` | maintainer |
| deepseek-harness | LM Studio at `127.0.0.1:1234/v1/models` lists `qwen/qwen3.5-9b` | **LM Studio is not installed on `factory`** (checked 2026-12-21 with `command -v lms`). Install it, download the model, start the server. The probe checks the model is *listed*, which in LM Studio can include downloaded-but-unloaded models | maintainer |
| aider | one of `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `GEMINI_API_KEY`, `DEEPSEEK_API_KEY`, `OPENROUTER_API_KEY`, `MISTRAL_API_KEY` is set, or `~/.aider.conf.yml` has an `openai-api-key`/`anthropic-api-key`/`api-key` line | export a key into the nightly's environment, or write the conf | maintainer (paid API key; aider has no subscription login) |
| mistral-vibe | `MISTRAL_API_KEY` set, or `$VIBE_HOME`/`~/.vibe/.env` has it | key from console.mistral.ai | maintainer |
| mistral-vibe-v3 | keychain item for service `vibe` exists | sign in once per `VIBE_HOME`: `VIBE_HOME=<dir> vibe --setup` | maintainer. **The probe does not see an account sign-in made over SSH.** Measured on `factory` with vibe 3.2.9 (2026-12-25): that sign-in is the file `oidc_tokens.json` in its `VIBE_HOME`, and no keychain item exists for `vibe`, `ai.mistral.vibe` or `ai.mistral.vibe.oidc`. So the column stays NOT RUN here until the probe also reads that file. For an API key in the keychain, set `AGENT_PREFLIGHT_VIBE_KEYCHAIN_SERVICE` to its service name |
| copilot | a token env var (`COPILOT_GITHUB_TOKEN`, `GH_TOKEN`, `GITHUB_TOKEN`), or keychain item `copilot-cli`, or a `gh` login in `$GH_CONFIG_DIR`/`~/.config/gh/hosts.yml` | `copilot` login or `gh auth login` | maintainer. **The keychain service name is unmeasured** (no copilot CLI on `factory`); override with `AGENT_PREFLIGHT_COPILOT_KEYCHAIN_SERVICE`. A `gh` login proves a GitHub account, not a Copilot entitlement |
| gemini-cli | `GEMINI_API_KEY` is non-empty | export an AI Studio key into the nightly's environment (the driver refuses without it) | maintainer |
| kiro-cli | a file in `~/.aws/sso/cache` has an `accessToken` and an unexpired `expiresAt` | `kiro-cli login` | maintainer. A token with no parseable expiry is NOT RUN, named "undeterminable". The CLI may refresh an expired access token itself (assumed, not verified); the probe still reports it, because a refresh is not observable without running the CLI |
| antigravity | `~/.gemini/oauth_creds.json` has an `access_token` and a numeric `expiry_date` in the future | `agy` first-run browser login | **maintainer-only: Google OAuth re-auth.** Its real lifetime is **not measured** here (the file is absent on `factory`); an expiry that cannot be read is NOT RUN, never assumed ok. Record the observed lifetime here once measured |
| muse | **never** (always NOT RUN) | none can help | **maintainer decision.** muse prompts for the keychain on every new daemon (#2062) and the rig starts one daemon per cell, so an unattended run would block. This stands until a separate decision changes the rig |
| junie | **never** (always NOT RUN) | none | no driver and no precheck arm |
| kiro-ide | `~/.aws/sso/cache/kiro-auth-token.json` has a non-empty `refreshToken` | sign in inside Kiro IDE itself (a browser login) | maintainer. The file's own expiry is not asked, because the access token lives one hour and the app renews it in place: measured with 1.7.76 on 2026-12-27, a running Kiro moved the expiry on by an hour, 2.5 minutes before it was due. **Not measured:** a first start with an access token that has already expired; the app's own code renews it then too, and if that fails the driver refuses with "nobody is signed in". An API key in `KIRO_API_KEY` is not used |

A key in the environment reaches a night started by hand. The scheduled night
(`tools/nightly-agents-run.sh`) passes none on, so gemini-cli, and aider without a
conf file, are NOT RUN there.

## What is not here

- Installing agents: #2230.
- The shared-host claudecode skip, and the nightly's reporting: #2231.
- Any driver, `run-cell.sh` or daemon change.

## Running it by hand

```
source tools/onboarding-factory/scripts/lib/agent-preflight.sh
for a in $AGENT_PREFLIGHT_COLUMNS; do printf '%s\t' "$a"; agent_preflight "$a"; done
```

Tests: `bash tools/onboarding-factory/scripts/lib/agent-preflight_test.sh` (run it
under `/bin/bash` 3.2 and under a bash 5; CI has 3.2 only) and
the mutation fixture `bash tools/lib/agent-preflight-mutations_test.sh`.

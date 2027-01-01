<div align="center">

# ✦ Irrlicht — Menu-Bar Lights for AI Coding Agents (macOS)

![UI Features](assets/explainer.png)

[![Coverage](https://img.shields.io/endpoint?url=https%3A%2F%2Fgist.githubusercontent.com%2Fingo-eichhorst%2F9f14c8e5f25c1ccf5d6500c1685fd9fb%2Fraw%2Fcoverage.json&color=%238B5CF6)](https://github.com/ingo-eichhorst/Irrlicht/actions/workflows/coverage.yml)
[![License](https://img.shields.io/badge/license-MIT-orange?color=%23FF9500)](LICENSE)
[![Version](https://img.shields.io/badge/dynamic/json?url=https%3A%2F%2Fraw.githubusercontent.com%2Fingo-eichhorst%2FIrrlicht%2Fmain%2Fversion.json&query=%24.version&label=version&color=%2334C759)](version.json)

[![CodeScene](https://img.shields.io/endpoint?url=https%3A%2F%2Fgist.githubusercontent.com%2Fingo-eichhorst%2F9f14c8e5f25c1ccf5d6500c1685fd9fb%2Fraw%2Fcodescene.json)](https://github.com/ingo-eichhorst/Irrlicht/actions/workflows/codescene-badge.yml)
[![ARS](https://img.shields.io/endpoint?url=https%3A%2F%2Fgist.githubusercontent.com%2Fingo-eichhorst%2F9f14c8e5f25c1ccf5d6500c1685fd9fb%2Fraw%2Fars.json)](https://github.com/ingo-eichhorst/agent-readyness)
[![Security Rating](https://sonarcloud.io/api/project_badges/measure?project=ingo-eichhorst_Irrlicht&metric=security_rating)](https://sonarcloud.io/summary/overall?id=ingo-eichhorst_Irrlicht)
[![Reliability Rating](https://sonarcloud.io/api/project_badges/measure?project=ingo-eichhorst_Irrlicht&metric=reliability_rating)](https://sonarcloud.io/summary/overall?id=ingo-eichhorst_Irrlicht)
[![Maintainability Rating](https://sonarcloud.io/api/project_badges/measure?project=ingo-eichhorst_Irrlicht&metric=sqale_rating)](https://sonarcloud.io/summary/overall?id=ingo-eichhorst_Irrlicht)

[🌐 Landing Page](https://ingo-eichhorst.github.io/Irrlicht/) · [📖 Documentation](https://ingo-eichhorst.github.io/Irrlicht/docs/quickstart.html) · [📦 Latest Release](https://github.com/ingo-eichhorst/Irrlicht/releases/latest)

</div>

> 🟣 working · 🟠 waiting · 🟢 ready · 🔴 error — one ambient dot per session, multi-agent, one-click setup.

## Install

**Homebrew (recommended):**

```sh
brew tap ingo-eichhorst/irrlicht
brew install --cask irrlicht
```

**curl:**

```sh
curl -fsSL https://irrlicht.io/install.sh | sh
```

**DMG:** download `Irrlicht-<version>.dmg` from [Releases](https://github.com/ingo-eichhorst/Irrlicht/releases) and drag **Irrlicht.app** to **Applications**.

**Inside Claude Code (optional):** a read-only panel beside the chat that lists every session the daemon watches, plus your quota. Type this at a Claude Code prompt, then open the panel with `/irrlicht` ([details](platforms/claude-code/README.md)):

```
/plugin install irrlicht-panel --marketplace ingo-eichhorst/Irrlicht
```

→ [Quickstart](https://ingo-eichhorst.github.io/Irrlicht/docs/quickstart.html) gets you to your first purple dot in 60 seconds.

## What it does

- **A menu-bar dot per session** — 🟣 working, 🟠 waiting, 🟢 ready, 🔴 error
- **Context-pressure gauge** — 🟢 → 🟡 → 🔴 → ⚠️ before the auto-compact cliff, so you can `/compact` while quality is still intact
- **Live per-session cost in USD** — model-aware via LiteLLM pricing
- **History view** — spend over time with projection, attribution by project / branch / model, a productive-vs-reverted yield ratio, DORA metrics, and an Activity Matrix of working/waiting/ready/error agent counts per project (macOS app + web dashboard)
- **Subagent trees** — parent ↔ Explore / Plan / background agents, not just the parent
- **Git-aware grouping** — sessions clustered by project, branch, worktree
- **Real-time** — <1s latency via kqueue file watching; no polling

## Supported agents

Stages: `stable` production-ready · `beta` feature-complete, edge cases remain · `alpha` core detection works (state only, metrics not claimed) · `planned` on the roadmap.

The **14 onboarded coding agents** below declare their stage in [`replaydata/agents/adapters.json`](replaydata/agents/adapters.json) (OpenCode twice: `opencode` for 1.x, `opencode-v2` for 2.x; Mistral Vibe twice: `mistral-vibe` for 2.x, `mistral-vibe-v3` for 3.x), and the onboarding factory's `of validate` check ([`tools/onboarding-factory`](tools/onboarding-factory)) fails if a stage claims more than a core set of 12 recorded test scenarios earns. Junie has an adapter (the daemon-side integration that reads one agent's sessions — see the [Adapters reference](https://ingo-eichhorst.github.io/Irrlicht/docs/adapters.html)) but remains `planned` until recordings earn its maturity claim. Other orchestrator, platform, and `planned` rows are editorial and have no adapter.

**Coding agents**

| Agent          | Stage   |
| -------------- | ------- |
| Claude Code    | beta    |
| OpenAI Codex   | beta    |
| Pi             | beta    |
| Aider          | alpha   |
| OpenCode       | alpha (1.x) · stable (2.x) |
| Kiro CLI       | alpha   |
| Gemini CLI     | alpha   |
| Antigravity    | alpha   |
| Mistral Vibe   | alpha   |
| GitHub Copilot | alpha   |
| Hermes Agent   | alpha   |
| Muse           | alpha   |
| DeepSeek Harness | alpha |
| Junie          | planned |
| Kiro IDE       | alpha   |
| Cursor Agent   | planned |
| Amp            | planned |

**Orchestrators** (tools that coordinate multiple agent sessions/rigs, rather than being a single coding agent)

| Orchestrator          | Stage   |
| --------------------- | ------- |
| Gas Town              | alpha   |
| Worker list (any pool that writes a [status file](https://irrlicht.io/docs/worker-list.html)) | alpha   |
| Claude Squad          | planned |
| Custom (plugin API)   | planned |

**Platforms**

| Platform              | Stage   | Access                    |
| --------------------- | ------- | ------------------------- |
| macOS (menu bar app)  | beta    | [Releases](https://github.com/ingo-eichhorst/Irrlicht/releases/latest) |
| Web dashboard         | beta    | `http://127.0.0.1:7837`   |
| CLI                   | alpha   | `irrlicht-ls` (`-w` for watch) — on PATH after the curl or PKG install; Homebrew and DMG drag-installs: Settings → Advanced Settings → Command-Line Tool → Install Command-Line Tool |
| VS Code extension     | alpha   | sideload the `.vsix` — see [platforms/vscode/README.md](platforms/vscode/README.md) |
| Claude Code panel     | alpha   | `/plugin install irrlicht-panel --marketplace ingo-eichhorst/Irrlicht` — see [platforms/claude-code/README.md](platforms/claude-code/README.md) |
| Herdr.app mod         | alpha   | see [platforms/herdr/mods/irrlicht/README.md](platforms/herdr/mods/irrlicht/README.md) |
| Linux (**daemon**-only — background service, no menu-bar UI) | alpha   | `curl -fsSL https://irrlicht.io/install.sh \| sh` |
| Windows               | planned | —                         |
| iOS / iPadOS          | planned | —                         |

→ [Adapters reference](https://ingo-eichhorst.github.io/Irrlicht/docs/adapters.html#maturity-stages) for stage criteria, watch paths, model detection, and roadmap.

## The menu bar icon is hidden

macOS gives every app a slice of the menu bar and hands out what's left in
launch order. On a 13" or 14" screen — or any screen with a crowded menu bar —
Irrlicht's icon can end up behind the notch or behind the frontmost app's
menus, where you can neither see nor click it. Four things to try, cheapest
first:

1. **Cmd-drag it somewhere you can see.** Hold ⌘ and drag the icon along the
   menu bar. Irrlicht asks macOS to remember the spot, so it should still be
   there after a quit and a relaunch.
2. **Set Grouping to Combined.** Settings → *Menu Bar Icon* → *Grouping* →
   **Combined**. Grouping applies to whichever style you already use, not a
   style of its own, so you keep the content you picked and only change how
   densely it is drawn: every project collapses into one dot with a session
   count, and on *Usage* the quota bars switch to the narrow, label-less
   layout the *Combined* style already uses. Its width then stops growing
   with your project count.

   Measured in points, by `cd platforms/macos && swift test --filter
   testMeasuredWidthOfEachStyle` (a committed test, not numbers typed by
   hand) — `+C` is Grouping set to Combined, the other columns the default
   *By project*:

   | projects | Lights | Lights+C | Usage | Usage+C | Combined | Combined+C |
   |---|---|---|---|---|---|---|
   | 1 | 10.00 | 18.50 | 50.00 | 20.80 | 36.80 | 45.30 |
   | 2 | 26.00 | 18.50 | 50.00 | 20.80 | 52.80 | 45.30 |
   | 3 | 42.00 | 18.50 | 50.00 | 20.80 | 68.80 | 45.30 |
   | 5 | 74.00 | 18.50 | 50.00 | 20.80 | 100.80 | 45.30 |
   | 6 | 90.00 | 18.50 | 50.00 | 20.80 | 116.80 | 45.30 |
   | 8 | 90.00 | 18.50 | 50.00 | 20.80 | 116.80 | 45.30 |

   Lights plateaus at 90.00 because the default slot budget draws five
   dot-groups plus an overflow marker (Settings → *Menu Bar Icon* → **Max
   projects**, 1–10). Combined costs width only in the trivial one-project
   case (18.50 against 10.00) and wins from two projects on, which is the
   crowded menu bar this section is about. On the default **By project**
   grouping, every style renders exactly what it always did.
3. **Mind the notch.** On a notched Mac the menu bar has a dead zone in the
   middle. macOS does not flow icons around it — an icon pushed into that
   range is simply not drawn. Removing any other status item, or switching
   Grouping to Combined, moves Irrlicht back out.
4. **Use a menu bar manager** if you run a lot of status items:
   [Ice](https://github.com/jordanbaird/Ice) (free, open source),
   [Bartender](https://www.macbartender.com/), or
   [Hidden Bar](https://github.com/dwarvesf/hidden). All three let you pin
   Irrlicht to the always-visible section.

If the icon is gone entirely and none of the above brings it back, Irrlicht is
probably not running — relaunch it from `/Applications`.

## Posture

Local-first · no telemetry · MIT · ~5 MB RAM · signed Homebrew cask · transcripts read-only.

## Why Irrlicht (vs. the rest)

- **Quota & cost trackers** ([ccusage](https://github.com/ryoppippi/ccusage), [codeburn](https://github.com/getagentseal/codeburn), [ClaudeBar](https://github.com/tddworks/ClaudeBar), [SessionWatcher](https://www.sessionwatcher.com/)) count tokens and dollars, not state.
- **Observability stacks** ([Langfuse](https://langfuse.com/integrations/frameworks/claude-agent-sdk), [SigNoz](https://signoz.io/blog/claude-code-monitoring-with-opentelemetry/)) need SDK instrumentation and a dashboard tab.
- **Single-agent monitors** ([Claude Status](https://github.com/gmr/claude-status), [Agent Sessions](https://github.com/jazzyalex/agent-sessions)) lock you to one CLI or one terminal.

Irrlicht is ambient (menu bar, not a window), multi-agent (Claude / Codex / Pi / Aider / OpenCode / Kiro CLI / Gemini CLI / Antigravity / Mistral Vibe / GitHub Copilot / Hermes Agent / Muse / Junie / Kiro IDE / DeepSeek Harness, plus the Gas Town and worker-list orchestrators, in one vocabulary), and transcript-driven — no SDK wrappers, no OpenTelemetry collectors, no dashboard tab to keep open.

## The problem (why this exists)

> *In Goethe's Faust, an Irrlicht guides the way through the night. This one guides you through your agents — who's working, who's waiting, and where you're needed next.*

Six concrete pains, every one documented:

- **You don't know which session needs you.** Claude Code's desktop notifications [don't fire inside tmux](https://github.com/anthropics/claude-code/issues/19976) — the most common multi-session setup.
- **Parallel sessions shred your attention.** *"The mental gymnastics of context switching wears me out and makes me wonder how well I'm steering each session"* ([dev.to](https://dev.to/datadeer/part-2-running-multiple-claude-code-sessions-in-parallel-with-git-worktree-165i)).
- **Context compaction silently wrecks quality.** Auto-compact fires at ~80% of the window, but the model degrades 20–30% before that ([MindStudio](https://www.mindstudio.ai/blog/claude-code-compact-command-context-management); [GitHub issue with hundreds of reactions](https://github.com/anthropics/claude-code/issues/13112)).
- **Cost runs away in the dark.** A recent prompt-caching bug silently inflated token usage 10–20× for weeks ([The Register](https://www.theregister.com/2026/03/31/anthropic_claude_code_limits/)) — visible only on the invoice.
- **Subagents are a black box.** Spawn three Explore agents and a background task; you see the parent, not each child.
- **Quota makes you agent-hop — and monitoring doesn't follow.** Burn Claude Code by 11am, fall back to Codex or Gemini; each agent has its own vocabulary for "working", "waiting", and "done".

*(Irrlicht is German for will-o'-the-wisp — a light that guides you through the dark.)*

## How it works

```
Transcript files → kqueue (fsnotify) → state machine → menu bar
```

Irrlicht reads the `.jsonl` transcripts your agents already write, persists each session as atomic JSON under `~/Library/Application Support/Irrlicht/instances/`, and renders dots in a SwiftUI menu-bar app over a local WebSocket. The app ships as a single `.app` bundle with the daemon embedded — no separate services, no version drift.

→ [Architecture](https://ingo-eichhorst.github.io/Irrlicht/docs/architecture.html) for the hexagonal pipeline and state-machine rules.

## For coding agents

Irrlicht is agent-verifiable by design — every session lives as atomic JSON at a known path, so any tool (including the coding agents themselves) can read live state and verify its own work.

- **State files:** `~/Library/Application Support/Irrlicht/instances/*.json`
- **Conventions and test gate:** [AGENTS.md](AGENTS.md)

## Next steps

[Documentation](https://ingo-eichhorst.github.io/Irrlicht/docs/) · [Installation](https://ingo-eichhorst.github.io/Irrlicht/docs/installation.html) · [Changelog](https://ingo-eichhorst.github.io/Irrlicht/docs/changelog.html) · [Issues](https://github.com/ingo-eichhorst/Irrlicht/issues) · [Discussions](https://github.com/ingo-eichhorst/Irrlicht/discussions)

## Star History

<a href="https://www.star-history.com/?repos=ingo-eichhorst%2FIrrlicht&type=date&legend=top-left">
 <picture>
   <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/chart?repos=ingo-eichhorst/Irrlicht&type=date&theme=dark&legend=top-left&sealed_token=39gJS4tcD4kfvmwSprUPlRZoS637fvMVuaDo4R6XMWxPrfCeqw1TvecoDt0U3RIOb4tDTO6pXDajykGfHvlgf076zXr_8PN0Z7wQ5lGT_snkSWc0UJdQAA" />
   <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/chart?repos=ingo-eichhorst/Irrlicht&type=date&legend=top-left&sealed_token=39gJS4tcD4kfvmwSprUPlRZoS637fvMVuaDo4R6XMWxPrfCeqw1TvecoDt0U3RIOb4tDTO6pXDajykGfHvlgf076zXr_8PN0Z7wQ5lGT_snkSWc0UJdQAA" />
   <img alt="Star History Chart" src="https://api.star-history.com/chart?repos=ingo-eichhorst/Irrlicht&type=date&legend=top-left&sealed_token=39gJS4tcD4kfvmwSprUPlRZoS637fvMVuaDo4R6XMWxPrfCeqw1TvecoDt0U3RIOb4tDTO6pXDajykGfHvlgf076zXr_8PN0Z7wQ5lGT_snkSWc0UJdQAA" />
 </picture>
</a>

## License

MIT License — see [LICENSE](LICENSE).

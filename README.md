# d1-router

[![CI](https://github.com/8prct/decision1-router/actions/workflows/ci.yml/badge.svg)](https://github.com/8prct/decision1-router/actions/workflows/ci.yml)

`d1` launches Claude Code or OpenAI Codex behind a small local proxy and sends each new turn to the cheapest model, and the lowest effort level, that can do the job. A small decision model reads your prompt and picks: [Microsoft-Decision-1](https://openrouter.ai/microsoft/microsoft-decision-1) or TypeSafe's [Jev](https://docs.typesafe.ai/), whichever you choose.

It is a Go take on the idea behind [jev-router](https://github.com/gargpratyush/jev-router): one binary, no Node, and every tier, model, threshold and classifier instruction in a config file you own.

- Easy turns ("rename this variable") go to a fast model; hard ones ("find this deadlock") go to a strong one.
- The model never changes in the middle of a turn, and routing never blocks one: if the classifier is slow or down, the turn runs on the model already in use.
- The work still runs on your own Claude and Codex logins. Your OpenRouter or TypeSafe key pays only for the classification call, which costs a few thousandths of a cent.

## Status

Early. What has and has not been checked:

- **Checked:** the automated test suite; real classifier calls for both Decision-1 and Jev through OpenRouter; and real single-turn sessions through Claude Code 2.1.322 (`d1 claude -p`) and Codex 0.170 (`d1 codex exec`), where easy prompts were routed down, hard ones stayed on the strong tier with a routed effort level, and every turn completed. The GPT-6.2 tiers were checked this way on 18 November 2026.
- **Not yet checked:** long interactive sessions with heavy tool use, the Claude Code status line in an interactive session, and Jev on TypeSafe's own API. The CLIs' request formats are not public, so a CLI update can need adjustments here; see [Limitations](#limitations).

## Quick start

**1. Install.** Requires Go 1.27 or later, and `claude` and/or `codex` on your `PATH`. macOS and Linux.

```sh
git clone https://github.com/8prct/decision1-router.git
cd decision1-router
go build -o ~/.local/bin/d1 ./cmd/d1     # any directory on your PATH works
```

**2. Add a key.** An OpenRouter key works for both classifiers; a TypeSafe key works for Jev.

```sh
mkdir -p ~/.config/d1-router
echo 'OPENROUTER_API_KEY=sk-or-...' > ~/.config/d1-router/env   # or JEV_API_KEY=... for a TypeSafe key
chmod 600 ~/.config/d1-router/env
```

Coming from jev-router? Your key in `~/.jev-router.env` is picked up as it is.

**3. Check the classifier.** This asks how a prompt would be routed and launches nothing:

```console
$ d1 route "our auth service intermittently deadlocks under load; find the root cause"
classifier:  decision-1 (OpenRouter, microsoft/microsoft-decision-1)
tier:        strong
model:       claude-opus-5-5
effort:      high (reasoning 0.76; thresholds 0.35, 0.65)
reason:      classifier/no-change
confidence:  1.00 (min_confidence 0.30)
latency:     587 ms
```

**4. Launch your CLI through `d1`.** Everything after `claude` or `codex` is passed on unchanged.

```sh
d1 claude          # instead of: claude
d1 codex           # instead of: codex
```

Without a key, `d1` says so in one line and starts the CLI with no routing.

## Using it

**Routing is on while "D1 Router" is the selected model.** `d1` adds that row to the model picker (`/model`) and starts the session on it.

| You want to | Do this |
|---|---|
| See what was chosen in Claude Code | Look at the status line: `claude-opus-5-5 · high (p=0.91)` is the model, the effort and the classifier's confidence. |
| See what was chosen in Codex | Each routed turn starts with `[d1] routed this turn to gpt-6.3-astra, effort high (classifier, confidence 0.91).` |
| Know why | `d1 explain` in another terminal, or `! d1 explain` inside Claude Code. |
| Force a model for one turn | Say so in the prompt: "use opus", "switch to haiku". |
| Turn routing off for a while | Pick any concrete model in the picker. Pick **D1 Router** again to resume. |
| Review how routing has gone | `d1 stats --since 7d` |

The picker and header keep saying "D1 Router"; they show the row you selected, not the model each turn was sent to.

## Choosing the classifier

Three ways, strongest first:

1. For one run: `d1 --classifier jev claude` (the flag goes before `claude` or `codex`).
2. For a shell: `export D1_CLASSIFIER=jev`
3. As the default: `use = "jev"` under `[classifier]` in the config file.

The value is `decision-1`, `jev` or `auto` (the default). What you get depends on the keys you have:

| Choice | OpenRouter key | TypeSafe key | Classifier used |
|---|---|---|---|
| `auto` | yes | either | Decision-1 through OpenRouter |
| `auto` | no | yes | Jev on TypeSafe's API |
| `decision-1` | yes | either | Decision-1 through OpenRouter |
| `decision-1` | no | either | none: needs `OPENROUTER_API_KEY` |
| `jev` | either | yes | Jev on TypeSafe's API |
| `jev` | yes | no | Jev through OpenRouter |

If the choice cannot be met, `d1` says which key is missing and starts the CLI without routing. A mistyped name stops with an error.

To compare the two on the same prompt:

```sh
d1 route --classifier decision-1 "find the cause of an intermittent deadlock"
d1 route --classifier jev        "find the cause of an intermittent deadlock"
```

## Commands

| Command | What it does |
|---|---|
| `d1 [--classifier NAME] claude [args…]` | Launch Claude Code with routing. |
| `d1 [--classifier NAME] codex [args…]` | Launch Codex with routing. |
| `d1 route "<prompt>"` | Show how a prompt would be routed. Launches nothing and logs nothing. Flags: `--classifier`, `--current <tier>`, `--context <tokens>`, `--cli claude\|codex`, `--json`. |
| `d1 explain [session]` | Explain the latest routing decision. |
| `d1 stats [--since 7d]` | Tier and effort mix, why routing held back, and latency, confidence and cost per classifier. |
| `d1 config init` | Write the default config file, ready to edit. |
| `d1 config path` | Print where the config file lives. |

## Tiers and tuning

Out of the box:

| Tier | Claude Code | Codex | For |
|---|---|---|---|
| `fast` | `claude-haiku-5-5` | `gpt-6-luna` | Trivial, mechanical or purely factual work |
| `balanced` | `claude-sonnet-5-5` | `gpt-6.2-sol` | Ordinary engineering with a clear, bounded shape |
| `strong` | `claude-opus-5-5` | `gpt-6.3-astra` | Hard reasoning, ambiguity or high blast radius |
| `long` | `claude-fable-5-2` | `gpt-6.3-astra` | Very large or long-running work (off by default) |

For Codex this follows OpenAI's lineup: Sol is the everyday coding model and Astra the most capable, so `long` uses Astra too. To force a tier in a prompt, name it or its model family: "use haiku", "use sol", "use astra", "switch to opus".

To change any of it:

1. `d1 config init` writes `~/.config/d1-router/config.toml` with every default and a comment on each.
2. Edit the models, thresholds or tier descriptions, then try prompts with `d1 route "…"`. It writes nothing, so you can repeat it freely.
3. After real use, `d1 stats` shows whether the changes did what you wanted.

**New models are picked up automatically.** Each tier follows its model family to the newest version your account offers: when OpenAI lists a `gpt-6.4-astra` or Anthropic a `claude-opus-5-6`, the `strong` tier moves to it with no config change and no rebuild. It never moves to an older model than the one configured.

- **Codex:** `d1` reads the model list Codex downloads at startup (and Codex's cached copy before that).
- **Claude Code:** `d1` fetches Anthropic's model list once per session, in the background, with the login Claude Code is already using.
- **Seeing a switch:** the status line, the `[d1] routed …` line and `d1 explain` all show the model actually used; with `D1_DEBUG` set, the debug log records each tier a new list moves.
- **Pinning:** set `follow_latest = false` under `[models]` to use the tier models exactly as written.

You only need to edit the config when a family is renamed or repositioned, as when Sol stopped being OpenAI's strongest model.

## Documentation

- [How routing works](docs/routing.md): the request flow, the policy rules, and how effort is chosen.
- [Configuration reference](docs/configuration.md): every config key, environment variable and file.
- [Design notes](docs/design.md): request detection and body rewriting in detail.
- [Security](SECURITY.md): what leaves your machine, what is written to disk, and how to report a problem.

## Limitations

- The text of each new prompt is sent for classification: to OpenRouter and Microsoft (Decision-1), OpenRouter and TypeSafe (Jev with an OpenRouter key), or TypeSafe alone (Jev with a TypeSafe key). Tool output and earlier conversation are not sent.
- The classifier sees only the prompt, not your codebase, so it judges difficulty from how the request is worded.
- Claude Code's and Codex's request formats are not public contracts. A CLI update can stop new turns from being recognised, in which case every turn runs on the default tier until the detection is updated. `D1_DUMP` captures what the CLI now sends.
- Once a conversation is larger than `policy.downgrade_max_context_tokens` (20000 by default), the router only moves up a tier, never down, because switching models rebuilds the prompt cache. A Codex session starts above that size, so with the default Codex can be routed down only on a conversation's first turn; raise the limit if you want more downgrades.
- Effort routing assumes Claude Code carries effort in `output_config.effort` and Codex in `reasoning.effort`. If that changes, set `effort.enabled = false`.
- If `d1 claude` is killed outright, `d1-router` can be left saved as the default model in `~/.claude/settings.json`; the next `d1 claude` removes it.
- TypeSafe's own API reports no cost, so cost is shown only for calls made through OpenRouter.

## Development

```sh
go vet ./... && go test -race ./...
```

Tests use local fakes and make no network calls.

## License

[MIT](LICENSE)

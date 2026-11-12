# d1-router

[![CI](https://github.com/8prct/decision1-router/actions/workflows/ci.yml/badge.svg)](https://github.com/8prct/decision1-router/actions/workflows/ci.yml)

`d1` launches Claude Code or OpenAI Codex behind a small local proxy and routes each new turn to the cheapest model tier that can do it. The tier is chosen by a small decision model of your choice: [Microsoft-Decision-1](https://openrouter.ai/microsoft/microsoft-decision-1) or TypeSafe's [Jev](https://docs.typesafe.ai/), the model behind jev-router.

It is a Go port of the idea behind [jev-router](https://github.com/gargpratyush/jev-router), built to be owned and tuned: tiers, models, thresholds and the wording sent to the classifier all live in one config file.

## How it works

1. `d1 claude` or `d1 codex` starts a proxy on a random loopback port, points the real CLI at it, and adds a **D1 Router** row to the model picker.
2. When a request carries that row's model id (`d1-router`) and opens a new user turn, the proxy asks the classifier (Decision-1 or Jev, see [Choosing the classifier](#choosing-the-classifier)) which tier fits the prompt.
3. A policy function turns the answer into a final tier (see [Policy](#policy)), the proxy rewrites `model`, and the response streams back unchanged.
4. The same call returns a reasoning score, which picks the effort level for the turn (`low`, `medium` or `high` by default). It replaces the effort set in the CLI while **D1 Router** is selected.
5. Follow-up requests in the same turn (tool calls) reuse that tier and effort, so neither changes mid-task.
6. If the classifier is slow, down or rejects the key, the turn simply stays on the current model and the CLI's own effort. Routing never blocks a turn.

Your OpenRouter or TypeSafe key pays only for the classification call. The work itself runs on your existing Claude and Codex logins; their auth headers are forwarded untouched.

Picking any concrete model in the picker pauses routing until you select **D1 Router** again.

## Install

Requires Go 1.27 or later, plus `claude` and/or `codex` on your `PATH`. macOS and Linux only.

```sh
go install github.com/8prct/decision1-router/cmd/d1@latest
```

Or from a clone: `go build -o ~/.local/bin/d1 ./cmd/d1`.

Put a key where `d1` can find it: an OpenRouter key (works for both classifiers) or a TypeSafe key (Jev only). It looks in the process environment, then `~/.config/d1-router/env`. A `.env` in the current directory is deliberately ignored, so a repository you clone cannot swap in its own key (see [SECURITY.md](SECURITY.md)):

```sh
mkdir -p ~/.config/d1-router
echo 'OPENROUTER_API_KEY=sk-or-...' > ~/.config/d1-router/env   # or JEV_API_KEY=... for a TypeSafe key
chmod 600 ~/.config/d1-router/env
```

Coming from jev-router? Your key in `~/.jev-router.env` is picked up as it is, and with no OpenRouter key set, Jev is used automatically.

Without a key, `d1 claude` and `d1 codex` print one line and start the CLI with no routing.

## Choosing the classifier

Three ways to choose, strongest first:

1. For one run: `d1 --classifier jev claude` (the flag goes before `claude` or `codex`; anything after belongs to that CLI).
2. For a shell: `export D1_CLASSIFIER=jev`.
3. As the default: `use = "jev"` under `[classifier]` in the config.

The value is `decision-1`, `jev` or `auto` (the default). What you get depends on the keys you have:

| Choice | OpenRouter key | TypeSafe key | Classifier used |
|---|---|---|---|
| `auto` | yes | either | Decision-1 through OpenRouter |
| `auto` | no | yes | Jev on TypeSafe's API |
| `decision-1` | yes | either | Decision-1 through OpenRouter |
| `decision-1` | no | either | none: needs `OPENROUTER_API_KEY` |
| `jev` | either | yes | Jev on TypeSafe's API |
| `jev` | yes | no | Jev through OpenRouter |

When the choice cannot be met, `d1` says which key is missing and starts the CLI without routing. A mistyped name stops with an error instead.

To compare the two on the same prompt:

```sh
d1 route --classifier decision-1 "find the cause of an intermittent deadlock"
d1 route --classifier jev        "find the cause of an intermittent deadlock"
```

`d1 explain` names the classifier that answered, and `d1 stats` lists turns, median latency and mean confidence per classifier. Both classifiers share the same confidence and effort thresholds.

## Commands

| Command | What it does |
|---|---|
| `d1 [--classifier NAME] claude [args…]` | Launch Claude Code with routing. All arguments after `claude` pass through. |
| `d1 [--classifier NAME] codex [args…]` | Launch Codex with routing. All arguments after `codex` pass through. |
| `d1 route "<prompt>"` | Show how a prompt would be routed, without launching anything or logging it. Flags: `--classifier <name>`, `--current <tier>`, `--context <tokens>`, `--cli claude\|codex`, `--json`. |
| `d1 explain [session]` | Explain the latest routing decision (defaults to the most recent session). Inside Claude Code: `! d1 explain`. |
| `d1 stats [--since 7d]` | Summarise logged decisions: tier mix, reasons, classifier latency and cost. `--since` takes days (`7d`) or hours (`12h`). |
| `d1 config init` | Write the default config to the config path, for editing. |
| `d1 config path` | Print the config path. |

In Claude Code the status line shows the routed model, effort and confidence, for example `claude-opus-5-5 · high (p=0.91)`. If you already have a status line configured, `d1` keeps running it and prints its output on the next line. In Codex, each routed turn starts with a line such as `[d1] routed this turn to gpt-5.6-sol, effort high (classifier, confidence 0.91).`

## Effort

Each classified turn also gets an effort level, taken from Decision-1's `reasoning_required` score (0–1) and the thresholds in `[effort]`. With the defaults, a score below 0.35 is `low`, below 0.65 is `medium`, and anything higher is `high`.

- The routed level replaces the CLI's effort setting for that turn. Picking a concrete model puts your own setting back in charge.
- If the classifier gives no answer, or you named a model in the prompt (which skips the classifier), the CLI's effort is left as it is.
- A Claude tier with `effort = false` is sent no effort at all.
- In Codex, a level the routed model does not support falls back to that model's default.
- The effort shown in the status line, `d1 explain`, `d1 stats` and the logs is the level actually sent. `unchanged` means the router left the CLI's setting alone.

The default thresholds are a starting point and have not been tuned against real traffic; `d1 route` prints the score and the level for any prompt.

## Policy

Applied in order to each new turn:

1. **Override.** If the prompt says `use <alias>` or `switch to <alias>` (for example "use opus"), that tier wins and the classifier is not called.
2. **No answer.** If the classifier fails or names an unknown tier, the current tier is kept.
3. **Low confidence** (below `min_confidence`). A downgrade is refused; an upgrade is capped at `uncertain_ceiling`.
4. **Cache guard.** A downgrade is skipped when the conversation is larger than `downgrade_max_context_tokens`, because switching models rebuilds the prompt cache.
5. **Otherwise** the classifier's tier is used.

The result is then clamped to the tiers that are available: the nearest stronger tier is preferred, and `long` is never stepped up into unless it was the target.

## Configuration

`~/.config/d1-router/config.toml` (override the location with `D1_CONFIG`). Every key is optional; anything left out keeps its default. Unknown keys are rejected so a typo cannot be silently ignored.

| Key | Default | Meaning |
|---|---|---|
| `classifier.use` | `auto` | `auto`, `decision-1` or `jev`. See [Choosing the classifier](#choosing-the-classifier). |
| `classifier.decision1_model` | `microsoft/microsoft-decision-1` | Decision-1's model id on OpenRouter. |
| `classifier.jev_model` | `jev-latest` | Jev's model id on TypeSafe's API (used with a TypeSafe key). |
| `classifier.jev_openrouter_model` | `typesafe/jev-1.13` | Jev's model id on OpenRouter (used with an OpenRouter key). |
| `classifier.openrouter_endpoint` | `https://openrouter.ai/api/alpha/decisions` | OpenRouter's Decisions API. |
| `classifier.typesafe_endpoint` | `https://api.typesafe.ai/v1/systemone` | TypeSafe's API. |
| `classifier.timeout_ms` | `1500` | Timeout per attempt. |
| `classifier.deadline_ms` | `3000` | Limit for the whole routing call, including a retry. |
| `classifier.max_retries` | `1` | Retries on network errors, 429 and 5xx. A rejected key is never retried. |
| `policy.min_confidence` | `0.3` | Below this, downgrades are refused and upgrades capped. |
| `policy.uncertain_ceiling` | `balanced` | Highest tier a low-confidence upgrade may reach. |
| `policy.downgrade_max_context_tokens` | `20000` | Largest conversation in which a downgrade is still allowed. |
| `policy.default_tier` | `strong` | Tier used until a conversation's first routing decision. |
| `policy.allow_long` | `false` | Whether the `long` tier may be chosen. It can bill extra usage. |
| `effort.enabled` | `true` | Choose the effort level per turn. When off, the CLI's own setting is always kept. |
| `effort.levels` | `["low", "medium", "high"]` | Effort levels, lowest first. Add `xhigh` or `max` if your models accept them. |
| `effort.thresholds` | `[0.35, 0.65]` | `reasoning_required` score at which each next level starts; one fewer value than `levels`, ascending, within 0–1. |
| `log.log_prompts` | `true` | Store the first 200 characters of each prompt in the decision log. Per-session status files keep prompts regardless. |
| `tiers.<name>.claude` / `.codex` | see below | Model id the tier maps to for each CLI. |
| `tiers.<name>.thinking` / `.effort` | see below | Whether the Claude model accepts `thinking` and `effort`; unsupported fields are stripped from the request. |
| `tiers.<name>.aliases` | see below | Names that trigger an override ("use haiku"). |
| `tiers.<name>.what` / `.signals` / `.not_for` | see `d1 config init` | Description of the tier sent to the classifier. |
| `questions.tier` | see `d1 config init` | Instruction for the tier choice. |
| `questions.task_complexity`, `.reasoning_required`, `.tool_complexity` | see `d1 config init` | Instructions for the three 0–1 scores shown by `explain` and `route`. `reasoning_required` decides the effort level; the other two are informational. |

Default tiers:

| Tier | Claude Code | Codex | thinking / effort | Aliases |
|---|---|---|---|---|
| `fast` | `claude-haiku-5-5` | `gpt-5.6-luna` | no / no | haiku, fast, luna |
| `balanced` | `claude-sonnet-5-5` | `gpt-5.6-terra` | yes / yes | sonnet, balanced, terra |
| `strong` | `claude-opus-5-5` | `gpt-5.6-sol` | yes / yes | opus, strong, sol |
| `long` | `claude-fable-5-2` | `gpt-6-astra` | yes / yes | fable, long, astra |

## Environment variables

| Variable | Effect |
|---|---|
| `OPENROUTER_API_KEY` | OpenRouter key; works for Decision-1 and Jev. |
| `JEV_API_KEY`, `TYPESAFE_API_KEY` | TypeSafe key, for Jev on TypeSafe's own API. `JEV_API_KEY` wins if both are set. |
| `D1_CLASSIFIER` | `auto`, `decision-1` or `jev`; overrides `classifier.use`. |
| `D1_CONFIG` | Path to the config file. |
| `D1_DEBUG` | Append one line per routing decision, and the model the API reports serving, to `~/.local/state/d1-router/debug.log`. |
| `D1_DUMP` | A path prefix; each routed request body is written to `<prefix>.<unix-ms>.json`. Use it when a CLI update changes the request format. |
| `D1_NO_STATUSLINE` | Do not install the Claude Code status line. |
| `ANTHROPIC_BASE_URL` | If already set, it is used as the upstream for Claude Code instead of `api.anthropic.com`. |

## Tuning

1. Try prompts with `d1 route "…"`. It prints the recommended tier, confidence, per-tier probabilities and latency, and writes nothing.
2. Edit `config.toml` (`d1 config init` creates it) and run the same prompts again.
3. After real use, `d1 stats --since 7d` shows how often each tier was picked, how often routing held back and why, classifier latency, and cost.

## Files

| Path | Contents |
|---|---|
| `~/.config/d1-router/config.toml` | Configuration. |
| `~/.config/d1-router/env` | API keys. |
| `~/.jev-router.env` | jev-router's key file; read for a TypeSafe key only, if present. |
| `~/.local/state/d1-router/decisions.jsonl` | Decision log read by `d1 stats`. Rotated to `.1` past 10 MB. |
| `~/.local/state/d1-router/debug.log` | Debug lines, when `D1_DEBUG` is set. |
| `~/.local/state/d1-router/sessions/<session>.json` | Latest status per session, read by the status line and `d1 explain`. Removed after 7 days. |
| `~/.local/state/d1-router/sessions/claude-settings.json` | The status-line setting `d1 claude` passes to Claude Code. |

All of these are readable only by you.

## Limitations

- The text of each new prompt is sent for classification: to OpenRouter and Microsoft (Decision-1), OpenRouter and TypeSafe (Jev with an OpenRouter key), or TypeSafe alone (Jev with a TypeSafe key). Tool output and earlier conversation are not.
- TypeSafe's own API reports no cost, so `d1 stats` and `d1 route` show cost only for calls made through OpenRouter.
- The config keys `classifier.model` and `classifier.endpoint` were renamed; an older config file is rejected with a message naming the new keys.
- Claude Code's and Codex's request formats are not public contracts. A CLI update can stop new turns from being recognised, in which case every turn runs on `policy.default_tier` until the detection is updated. `D1_DUMP` captures what the CLI now sends.
- If `d1 claude` is killed outright, `d1-router` can be left saved as the default model in `~/.claude/settings.json`; the next `d1 claude` removes it.
- Effort routing assumes Claude Code carries effort in `output_config.effort` and Codex in `reasoning.effort`. If a CLI update moves the field, set `effort.enabled = false` until the router is updated.
- Decision-1 only sees the prompt, not your codebase, so it judges difficulty from the wording of the request.

## Security

See [SECURITY.md](SECURITY.md) for what leaves your machine, which files `d1` writes, the known open issues with their workarounds, and how to report a vulnerability.

## Development

```sh
go vet ./... && go test -race ./...
```

Tests use local fakes and make no network calls. [docs/design.md](docs/design.md) describes request detection, the policy and body rewriting in detail.

## License

[MIT](LICENSE)

# Configuration reference

Everything `d1` reads: the config file, environment variables, and the files it keeps. Run `d1 config init` to write a commented copy of the defaults to edit.

## Config file

`~/.config/d1-router/config.toml` (override the location with `D1_CONFIG`). Every key is optional; anything left out keeps its default. Unknown keys are rejected so a typo cannot be silently ignored. The keys `classifier.model` and `classifier.endpoint` from early versions were renamed to `classifier.decision1_model` and `classifier.openrouter_endpoint`; a file that still uses them is rejected with a message saying so.

| Key | Default | Meaning |
|---|---|---|
| `classifier.use` | `auto` | `auto`, `decision-1` or `jev`. See [Choosing the classifier](../README.md#choosing-the-classifier). |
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
| `models.follow_latest` | `true` | Move each tier to the newest model of its family that your account lists, never to an older one. The tier models below are the starting point and the fallback. `false` uses them exactly as written. |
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
| `fast` | `claude-haiku-5-5` | `gpt-6-luna` | no / no | haiku, fast, luna |
| `balanced` | `claude-sonnet-5-5` | `gpt-6.2-sol` | yes / yes | sonnet, balanced, sol |
| `strong` | `claude-opus-5-5` | `gpt-6.3-astra` | yes / yes | opus, strong, astra |
| `long` | `claude-fable-5-2` | `gpt-6.3-astra` | yes / yes | fable, long |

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

## Files

| Path | Contents |
|---|---|
| `~/.config/d1-router/config.toml` | Configuration. |
| `~/.config/d1-router/env` | API keys. |
| `~/.jev-router.env` | jev-router's key file; read for a TypeSafe key only, if present. |
| `~/.local/state/d1-router/models.json` | The model lists last seen for each CLI, so a session starts on the newest models before the CLI has fetched its own list. |
| `~/.local/state/d1-router/decisions.jsonl` | Decision log read by `d1 stats`. Rotated to `.1` past 10 MB. |
| `~/.local/state/d1-router/debug.log` | Debug lines, when `D1_DEBUG` is set. |
| `~/.local/state/d1-router/sessions/<session>.json` | Latest status per session, read by the status line and `d1 explain`. Removed after 7 days. |
| `~/.local/state/d1-router/sessions/claude-settings.json` | The status-line setting `d1 claude` passes to Claude Code. |

All of these are readable only by you.


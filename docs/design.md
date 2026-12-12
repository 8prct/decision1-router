# d1-router design

This is the reference for how `d1` behaves internally. The [README](../README.md) covers usage and [SECURITY.md](../SECURITY.md) the security model.

### Scope
- Wrap **both** Claude Code and Codex.
- Classifier: `microsoft/microsoft-decision-1` through OpenRouter.
- Language: **Go**.
- First version includes: editable config file, status line + explain, decision log + stats, dry-run route command.

### Design decisions
- **One binary with subcommands** rather than separate `*-claude` / `*-codex` executables: `d1 claude [args…]`, `d1 codex [args…]`, `d1 route "<prompt>"`, `d1 explain [session]`, `d1 stats`, `d1 statusline`, `d1 config init|path`. Everything after `claude`/`codex` passes through to the real CLI.
- **Decision-1 picks a tier, config maps tier to model.** jev lets the classifier pick among exact model IDs from the live account catalog. Here the four tiers are `fast`, `balanced`, `strong`, `long`, shared by both CLIs, and `config.toml` says which model each tier means per CLI. Simpler, and it puts model choice in the user's hands.
- **macOS/Linux only.** No Windows `.cmd` shim handling.
- **TOML needs one dependency** (`BurntSushi/toml`); everything else is standard library.
- **Existing status line is chained, not replaced.** `d1 statusline` prints its own segment, then runs the user's original status-line command with the same stdin and appends its output. (jev simply disables its status line when the user has one, which would make that feature invisible here.)
- **Override phrases are narrower than jev's**: `use <alias>` and `switch to <alias>` only. jev also matches `with …` / `on …`, which misfires on ordinary prose ("on long files").
- **`long` tier is opt-in** (`allow_long = false`), as in jev, because it can bill extra usage.
- **No in-CLI explain skill.** `d1 explain` is run from a shell (or `! d1 explain` inside Claude Code) and defaults to the most recent session.
- **Decision log stores the first 200 characters of each prompt** (file mode 0600), switchable off with `log_prompts = false`.
- **Connection pre-warm:** the proxy opens a TLS connection to openrouter.ai at startup so the first turn does not pay the handshake (jev measured ~900 ms cold vs ~300 ms warm for its classifier).

### Behaviour

**Fresh-turn detection (Claude, `/v1/messages`):** request has a non-empty `tools` array; the last message that is not role `system` has role `user` (Claude Code 2.1.322 appends system-role messages carrying hook context and tool additions after the prompt); its content has no `tool_result` block; prompt = its text blocks joined by `\n`, with `<system-reminder>` blocks and the record of local commands (`<local-command-caveat>`, `<command-name>`, `<command-message>`, `<command-args>`, `<local-command-stdout>`, `<local-command-stderr>`) removed and trimmed. Empty means not a fresh turn. Claude Code's own background requests are not fresh turns either: a prompt opening with `[SUGGESTION MODE:` or `The user stepped away and is coming back.`

**Fresh-turn detection (Codex, `POST …/responses`):** `input` is an array containing an item of type `additional_tools`; scanning `input` from the end, stop with "not fresh" at a `function_call_output` or `custom_tool_call_output`; the first `role: user` item with non-empty cleaned text is the prompt. Cleaning removes `<system-reminder>`/`<system_reminder>`, `<current_datetime>`, `<environment_context>` blocks. A prompt starting `Generate a concise, single-line task title` is auxiliary and ignored.

**Classifier request:**
```json
{
  "model": "microsoft/microsoft-decision-1",
  "state": {
    "request": "<prompt>",
    "session": { "current_tier": "strong", "context_tokens": 12345 }
  },
  "questions": {
    "tier": { "type": "choice", "instructions": "<cfg>", "criteria": { "fast": "<cfg>", "balanced": "<cfg>", "strong": "<cfg>" } },
    "task_complexity":    { "type": "score", "instructions": "<cfg>", "criteria": ["None", …, "Extreme"] },
    "reasoning_required": { "type": "score", "instructions": "<cfg>", "criteria": [ … ] },
    "tool_complexity":    { "type": "score", "instructions": "<cfg>", "criteria": [ … ] }
  }
}
```
`criteria` for `tier` contains only available tiers. Default wording is ported from jev-router `src/config.mjs` (`QUESTIONS`, `GUIDANCE`, the 10-level `COMPLEXITY_SCALE`). The three scores exist for `explain`/`stats` only; policy uses `tier` alone.

**Policy (pure function, ported from jev `src/policy.mjs`), in order:**
1. Prompt names a tier (`use|switch to` + alias) → that tier, reason `override`.
2. No classifier answer, or an unknown tier → keep current, reason `classifier-unavailable`.
3. Confidence < `min_confidence` (0.3): a downgrade is refused (`low-confidence-no-downgrade`); an upgrade is capped at max(current, `uncertain_ceiling` = `balanced`) (`low-confidence-capped`).
4. Downgrade while context > `downgrade_max_context_tokens` (20000) → keep current (`downgrade-not-worth-cache-rebuild`) Skipped on a conversation's first routed turn, when nothing is cached yet.
5. Otherwise the classifier's tier, reason `classifier`.

Every result is clamped to available tiers: prefer the nearest stronger tier, never stepping up into `long` unless `long` was the target; else the nearest weaker; else current. A clamp appends `+unavailable`; a result equal to current appends `/no-change`.

**Session state:** per conversation key (Claude: sha1 of `session_id|first message text`, first 12 hex chars, where `session_id` is parsed from the JSON string in `metadata.user_id`; Codex: sha1 of `prompt_cache_key`, else `client_metadata["x-codex-turn-metadata"]`, else `instructions|first user text`). At most 50 conversations kept, oldest evicted. Starting tier when none is pinned: `strong`.

**Non-sentinel model** = the user picked a model themselves: pass through untouched and mark the session `manual`.

**Body rewriting must not re-encode what it does not change.** Decode the top level into `map[string]json.RawMessage`; replace only `model`, and where needed `thinking`, `context_management`, `output_config`, `tools` (Claude) or `reasoning` (Codex). `messages` / `input` bytes pass through verbatim.

**Claude tier application:** set `model`. If the tier has `thinking = false`: delete `thinking`, drop `context_management.edits` entries whose `type` contains "thinking" (delete `context_management` if that empties it). If `effort = false`: delete `output_config.effort` (delete `output_config` if empty). Also port `sanitizeSchema` for `tools[].input_schema` (boolean `exclusiveMinimum`/`exclusiveMaximum` → numeric or removed), re-encoding `tools` only when something changed.

**Classifier selection:** the classifier is Decision-1 or Jev. The choice is `--classifier` (before the subcommand, or on `d1 route`), else `D1_CLASSIFIER`, else `classifier.use`, else `auto`. Keys come from the environment, then `~/.config/d1-router/env`, then jev-router's `~/.jev-router.env` (TypeSafe keys only); a `./.env` is never read. `auto` is Decision-1 with an OpenRouter key, otherwise Jev with a TypeSafe key. Explicit `jev` goes to TypeSafe's API when a TypeSafe key exists and through OpenRouter otherwise; explicit `decision-1` needs an OpenRouter key. A key is only ever sent to the provider that issued it. Both providers take the same request body and return the same answer shape, so one client serves both; TypeSafe's response has no cost, which is recorded as "not reported". An unknown classifier name is an error before anything launches; a choice with no usable key prints what is missing and starts the CLI without routing. Each decision records which classifier was asked.

**Effort:** each classified turn gets an effort level from the `reasoning_required` score: the level index is the number of `effort.thresholds` the score has reached. The level replaces the CLI's own effort and is pinned for the turn with the model. No classifier answer (failure, or an override that skips the classifier) means no level, and the CLI's effort is left as sent. Claude: set `output_config.effort`, creating `output_config` if absent; a tier with `effort = false` is sent none. Codex: set `reasoning.effort`; a level the routed model does not support falls to the model's default, and a request with no `reasoning` object only gains one when the catalog says the model supports the level. The recorded effort is the level actually sent.

**Codex specifics (ported from jev `src/codex-proxy.mjs`):** upstream is `https://chatgpt.com/backend-api/codex` when the path matches `/models` or the request has a `chatgpt-account-id` header, else `https://api.openai.com/v1`. The `/models` response gets a `d1-router` entry prepended (cloned from the balanced model's entry, `display_name` "D1 Router", `visibility: "list"`, `priority: 0`, `upgrade: null`) and is cached for effort clamping: if `reasoning.effort` is not in the routed model's `supported_reasoning_levels`, set it to that model's `default_reasoning_level`. On a routed 2xx SSE response, inject three events after the first SSE event (`response.output_item.added`, `response.output_text.delta`, `response.output_item.done`, a `commentary`-phase assistant message) reading `[d1] routed this turn to <model> (<reason>, confidence 0.NN).`

**Launch (Claude):** resolve `claude` on PATH; start proxy; set `ANTHROPIC_BASE_URL=http://127.0.0.1:<port>`, `CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1`, `ANTHROPIC_CUSTOM_MODEL_OPTION=d1-router`, `ANTHROPIC_CUSTOM_MODEL_OPTION_NAME=D1 Router`, `ANTHROPIC_CUSTOM_MODEL_OPTION_DESCRIPTION=Route each turn to the cheapest model that can do it`, `ANTHROPIC_CUSTOM_MODEL_OPTION_SUPPORTED_CAPABILITIES=thinking,adaptive_thinking,interleaved_thinking,effort,max_effort`, `CLAUDE_CODE_DISABLE_UNKNOWN_MODEL_WINDOW_ENFORCEMENT=1`, and `ANTHROPIC_MODEL=d1-router` unless already set. Prepend `--settings ~/.local/state/d1-router/sessions/claude-settings.json` containing `{"statusLine":{"type":"command","command":"\"<d1 path>\" statusline"}}` unless `D1_NO_STATUSLINE` is set; export the user's original status-line command as `D1_CHAIN_STATUSLINE`. On exit, if `~/.claude/settings.json` has `"model": "d1-router"`, restore the value captured at launch.

**Launch (Codex):** resolve `codex`; prepend `--model d1-router` unless the user passed `--model`/`-m`; add `--config` overrides `model_provider="d1"`, `model_providers.d1.name="D1 Router"`, `.base_url="http://127.0.0.1:<port>"`, `.wire_api="responses"`, `.requires_openai_auth=true`, `.supports_websockets=false`.

**No API key:** print one line to stderr and launch the real CLI with no proxy.

**Config** at `~/.config/d1-router/config.toml` (override with `D1_CONFIG`); a missing file means built-in defaults. Key from process env, then `~/.config/d1-router/env`. A `./.env` is never read, so a cloned repository cannot supply its own key.

```toml
[classifier]
use = "auto"                                # "auto", "decision-1" or "jev"
decision1_model = "microsoft/microsoft-decision-1"
jev_model = "jev-latest"                    # with a TypeSafe key
jev_openrouter_model = "typesafe/jev-1.13"  # with an OpenRouter key
openrouter_endpoint = "https://openrouter.ai/api/alpha/decisions"
typesafe_endpoint = "https://api.typesafe.ai/v1/systemone"
timeout_ms = 1500        # per attempt
deadline_ms = 3000       # whole routing call
max_retries = 1

[policy]
min_confidence = 0.3
uncertain_ceiling = "balanced"
downgrade_max_context_tokens = 20000
default_tier = "strong"
allow_long = false

[effort]
enabled = true
levels = ["low", "medium", "high"]   # lowest first
thresholds = [0.35, 0.65]            # reasoning_required score at which the next level starts

[models]
follow_latest = true                 # tiers follow their model family to the newest listed

[log]
log_prompts = true

[tiers.fast]
claude = "claude-haiku-5-5"
codex = "gpt-6-luna"
thinking = false
effort = false
aliases = ["haiku", "fast", "luna"]
what = "Trivial, mechanical, or purely factual work."
signals = ["Rename, reformat, comment, or run one obvious command"]
not_for = "Design judgement or multi-file reasoning."

[tiers.balanced]   # claude-sonnet-5-5 / gpt-6.2-sol,   thinking+effort true, aliases sonnet|balanced|sol
[tiers.strong]     # claude-opus-5-5   / gpt-6.3-astra, aliases opus|strong|astra
[tiers.long]       # claude-fable-5-2  / gpt-6.3-astra, aliases fable|long

[questions]        # instructions for tier, task_complexity, reasoning_required, tool_complexity
```

**Model families:** with `models.follow_latest` on, a tier's configured model is a family plus a version (`gpt-6.3-astra` is family `astra`, version 6.3; `claude-opus-5-5` is family `opus`, version 5.5; a dated suffix such as `-20251001` is ignored). The tier runs on the highest version of that family in the account's model list, compared numerically (6.10 is newer than 6.9), and never on a lower one than configured; an id that names no family (`gpt-reserve`) is used as written. Codex lists come from the `/models` response the proxy already rewrites (only `visibility: "list"` entries usable through the API), seeded at launch from `~/.codex/models_cache.json`. Claude lists come from `GET /v1/models?limit=1000`, which the proxy sends once per session in the background with the headers of the first routed request, because Claude Code does not request the list itself in print mode. Lists are saved to `~/.local/state/d1-router/models.json` (0600) for the next launch.

**Files written at runtime:** status per session in `~/.local/state/d1-router/sessions/<session>.json` (dir 0700 and refused if it is a symlink or owned by another user, file 0600, last 20 decisions as `history`, files older than 7 days pruned on first write); decision log appended to `~/.local/state/d1-router/decisions.jsonl` (0600; when it exceeds 10 MB it is renamed to `decisions.jsonl.1`, replacing any previous one).

### Non-goals
- Routing the work itself through OpenRouter.
- Windows support; npm/Homebrew packaging.
- Live model-catalog discovery for Claude tiers.
- Changing models mid-turn.

### Anti-goals
- Routing must never block or break a turn. Any failure in classification, status writing or logging leaves the request going out on the current model.
- Never corrupt or reorder the conversation content sent upstream.
- Never leave `d1-router` saved as the default model in `~/.claude/settings.json`; plain `claude` would then fail.
- Never silently disable the user's existing status line.


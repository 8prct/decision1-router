# How routing works

This page describes what `d1` does on each turn: the request flow, the policy that turns a classifier answer into a tier, and how the effort level is chosen. For the request formats and body rewriting in full detail, see [design.md](design.md).

## Request flow

1. `d1 claude` or `d1 codex` starts a proxy on a random loopback port, points the real CLI at it, and adds a **D1 Router** row to the model picker.
2. When a request carries that row's model id (`d1-router`) and opens a new user turn, the proxy asks the classifier (Decision-1 or Jev, see [Choosing the classifier](../README.md#choosing-the-classifier)) which tier fits the prompt.
3. A policy function turns the answer into a final tier (see [Policy](#policy)), the proxy rewrites `model`, and the response streams back unchanged.
4. The same call returns a reasoning score, which picks the effort level for the turn (`low`, `medium` or `high` by default). It replaces the effort set in the CLI while **D1 Router** is selected.
5. Follow-up requests in the same turn (tool calls) reuse that tier and effort, so neither changes mid-task.
6. If the classifier is slow, down or rejects the key, the turn simply stays on the current model and the CLI's own effort. Routing never blocks a turn.

Your OpenRouter or TypeSafe key pays only for the classification call. The work itself runs on your existing Claude and Codex logins; their auth headers are forwarded untouched.

Picking any concrete model in the picker pauses routing until you select **D1 Router** again.

## Policy

Applied in order to each new turn:

1. **Override.** If the prompt says `use <alias>` or `switch to <alias>` (for example "use opus"), that tier wins and the classifier is not called.
2. **No answer.** If the classifier fails or names an unknown tier, the current tier is kept.
3. **Low confidence** (below `min_confidence`). A downgrade is refused; an upgrade is capped at `uncertain_ceiling`.
4. **Cache guard.** A downgrade is skipped when the conversation is larger than `downgrade_max_context_tokens`, because switching models rebuilds the prompt cache. It does not apply to a conversation's first turn, when nothing has been cached yet.
5. **Otherwise** the classifier's tier is used.

The result is then clamped to the tiers that are available: the nearest stronger tier is preferred, and `long` is never stepped up into unless it was the target.

## Effort

Each classified turn also gets an effort level, taken from the classifier's `reasoning_required` score (0–1) and the thresholds in `[effort]`. With the defaults, a score below 0.35 is `low`, below 0.65 is `medium`, and anything higher is `high`.

- The routed level replaces the CLI's effort setting for that turn. Picking a concrete model puts your own setting back in charge.
- If the classifier gives no answer, or you named a model in the prompt (which skips the classifier), the CLI's effort is left as it is.
- A Claude tier with `effort = false` is sent no effort at all.
- In Codex, a level the routed model does not support falls back to that model's default.
- The effort shown in the status line, `d1 explain`, `d1 stats` and the logs is the level actually sent. `unchanged` means the router left the CLI's setting alone.

The default thresholds are a starting point and have not been tuned against real traffic; `d1 route` prints the score and the level for any prompt.


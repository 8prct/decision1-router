// Package policy turns a classifier answer into the tier a turn will actually run on.
package policy

import (
	"regexp"
	"slices"
	"strings"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/decision"
)

type Input struct {
	Prompt        string
	Answer        *decision.Answer // nil when the classifier failed
	Current       string           // tier in use, i.e. what the prompt cache was built on
	Available     []string
	ContextTokens int
	// FirstTurn is true for a conversation's first routed turn. Nothing has been cached on
	// any model yet, so the cache guard does not apply.
	FirstTurn bool
}

type Result struct {
	Tier    string
	Reason  string
	Changed bool
}

// DetectOverride returns the tier the user named explicitly ("use opus", "switch to fast"),
// or "" if the prompt names none.
func DetectOverride(cfg *config.Config, prompt string) string {
	for _, name := range config.TierNames {
		aliases := cfg.Tiers[name].Aliases
		if len(aliases) == 0 {
			continue
		}
		quoted := make([]string, len(aliases))
		for i, a := range aliases {
			quoted[i] = regexp.QuoteMeta(a)
		}
		re, err := regexp.Compile(`(?i)\b(?:use|switch to)\s+(?:` + strings.Join(quoted, "|") + `)\b`)
		if err == nil && re.MatchString(prompt) {
			return name
		}
	}
	return ""
}

// clamp picks the nearest available tier, preferring a stronger one so a hard task is never
// silently handed to a weaker model, but never stepping up into "long" (which can bill extra)
// unless that was the target. It returns "" when nothing is available.
func clamp(tier string, available []string) string {
	if slices.Contains(available, tier) {
		return tier
	}
	rank := config.Rank(tier)
	for i := rank + 1; i < len(config.TierNames); i++ {
		t := config.TierNames[i]
		if slices.Contains(available, t) && (t != "long" || tier == "long") {
			return t
		}
	}
	for i := rank - 1; i >= 0; i-- {
		if slices.Contains(available, config.TierNames[i]) {
			return config.TierNames[i]
		}
	}
	return ""
}

// Effort maps the classifier's reasoning score to an effort level, or "" when effort routing
// is off or there is no answer, in which case the CLI's own effort setting is left alone.
func Effort(cfg *config.Config, answer *decision.Answer) string {
	levels := cfg.Effort.Levels
	if !cfg.Effort.Enabled || answer == nil || len(levels) == 0 {
		return ""
	}
	index := 0
	for _, threshold := range cfg.Effort.Thresholds {
		if answer.ReasoningRequired >= threshold {
			index++
		}
	}
	return levels[min(index, len(levels)-1)]
}

// Decide is pure and total: any missing, malformed or unavailable input falls back to the
// tier already in use.
func Decide(cfg *config.Config, in Input) Result {
	settle := func(tier, reason string) Result {
		final := clamp(tier, in.Available)
		if final == "" {
			final = in.Current
		}
		if final != tier {
			reason += "+unavailable"
		}
		if final == in.Current {
			reason += "/no-change"
		}
		return Result{Tier: final, Reason: reason, Changed: final != in.Current}
	}

	if override := DetectOverride(cfg, in.Prompt); override != "" {
		return settle(override, "override")
	}
	if in.Answer == nil || config.Rank(in.Answer.Tier) < 0 {
		return settle(in.Current, "classifier-unavailable")
	}

	target, current := config.Rank(in.Answer.Tier), config.Rank(in.Current)
	if in.Answer.HasConfidence && in.Answer.Confidence < cfg.Policy.MinConfidence {
		if target < current {
			return settle(in.Current, "low-confidence-no-downgrade")
		}
		ceiling := max(current, config.Rank(cfg.Policy.UncertainCeiling))
		if target > ceiling {
			return settle(config.TierNames[ceiling], "low-confidence-capped")
		}
	}
	if target < current && !in.FirstTurn && in.ContextTokens > cfg.Policy.DowngradeMaxContextTokens {
		return settle(in.Current, "downgrade-not-worth-cache-rebuild")
	}
	return settle(in.Answer.Tier, "classifier")
}

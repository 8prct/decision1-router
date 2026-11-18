package policy

import (
	"testing"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/decision"
)

func answer(tier string, confidence float64) *decision.Answer {
	return &decision.Answer{Tier: tier, Confidence: confidence, HasConfidence: true}
}

func TestDetectOverride(t *testing.T) {
	cfg := config.Default()
	cases := map[string]string{
		"use opus for this":               "strong",
		"please Switch To haiku":          "fast",
		"use the balanced model":          "",
		"switch to sol and fix the build": "balanced",
		"use astra for the migration":     "strong",
		"use terra":                       "",
		"use fable":                       "long",
		"work on long files":              "",
		"refactor with fast paths":        "",
		"use fastify for the server":      "",
		"reuse opus":                      "",
		"":                                "",
	}
	for prompt, want := range cases {
		if got := DetectOverride(cfg, prompt); got != want {
			t.Errorf("DetectOverride(%q) = %q, want %q", prompt, got, want)
		}
	}
}

func TestDecide(t *testing.T) {
	three := []string{"fast", "balanced", "strong"}
	four := []string{"fast", "balanced", "strong", "long"}
	cases := []struct {
		name string
		in   Input
		want Result
	}{
		{"override wins over the classifier",
			Input{Prompt: "use opus for this", Answer: answer("fast", 0.9), Current: "fast", Available: three},
			Result{"strong", "override", true}},
		{"override to the current tier",
			Input{Prompt: "use opus", Current: "strong", Available: three},
			Result{"strong", "override/no-change", false}},
		{"override to an unavailable tier steps down from long",
			Input{Prompt: "use fable", Current: "fast", Available: three},
			Result{"strong", "override+unavailable", true}},
		{"no answer keeps current",
			Input{Prompt: "x", Current: "balanced", Available: three},
			Result{"balanced", "classifier-unavailable/no-change", false}},
		{"unknown tier keeps current",
			Input{Prompt: "x", Answer: answer("gigantic", 0.9), Current: "balanced", Available: three},
			Result{"balanced", "classifier-unavailable/no-change", false}},
		{"low confidence refuses a downgrade",
			Input{Prompt: "x", Answer: answer("fast", 0.2), Current: "strong", Available: three},
			Result{"strong", "low-confidence-no-downgrade/no-change", false}},
		{"low confidence caps an upgrade at the ceiling",
			Input{Prompt: "x", Answer: answer("strong", 0.2), Current: "fast", Available: three},
			Result{"balanced", "low-confidence-capped", true}},
		{"low confidence upgrade within the ceiling is allowed",
			Input{Prompt: "x", Answer: answer("balanced", 0.2), Current: "fast", Available: three},
			Result{"balanced", "classifier", true}},
		{"low confidence never lowers a tier already above the ceiling",
			Input{Prompt: "x", Answer: answer("long", 0.2), Current: "strong", Available: four},
			Result{"strong", "low-confidence-capped/no-change", false}},
		{"large context blocks a downgrade",
			Input{Prompt: "x", Answer: answer("fast", 0.9), Current: "strong", Available: three, ContextTokens: 30000},
			Result{"strong", "downgrade-not-worth-cache-rebuild/no-change", false}},
		{"large context does not block an upgrade",
			Input{Prompt: "x", Answer: answer("strong", 0.9), Current: "fast", Available: three, ContextTokens: 30000},
			Result{"strong", "classifier", true}},
		{"small context allows a downgrade",
			Input{Prompt: "x", Answer: answer("fast", 0.9), Current: "strong", Available: three, ContextTokens: 1000},
			Result{"fast", "classifier", true}},
		{"same tier",
			Input{Prompt: "x", Answer: answer("strong", 0.9), Current: "strong", Available: three},
			Result{"strong", "classifier/no-change", false}},
		{"long is clamped down when unavailable",
			Input{Prompt: "x", Answer: answer("long", 0.9), Current: "strong", Available: three},
			Result{"strong", "classifier+unavailable/no-change", false}},
		{"clamp prefers the nearest stronger tier",
			Input{Prompt: "x", Answer: answer("balanced", 0.9), Current: "fast", Available: []string{"fast", "strong"}},
			Result{"strong", "classifier+unavailable", true}},
		{"clamp never steps up into long",
			Input{Prompt: "x", Answer: answer("strong", 0.9), Current: "fast", Available: []string{"fast", "long"}},
			Result{"fast", "classifier+unavailable/no-change", false}},
		{"missing confidence is treated as confident",
			Input{Prompt: "x", Answer: &decision.Answer{Tier: "fast"}, Current: "strong", Available: three},
			Result{"fast", "classifier", true}},
		{"nothing available keeps current",
			Input{Prompt: "x", Answer: answer("fast", 0.9), Current: "strong", Available: nil},
			Result{"strong", "classifier+unavailable/no-change", false}},
	}
	cfg := config.Default()
	for _, c := range cases {
		if got := Decide(cfg, c.in); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestEffort(t *testing.T) {
	cfg := config.Default()
	score := func(v float64) *decision.Answer { return &decision.Answer{Tier: "balanced", ReasoningRequired: v} }
	cases := []struct {
		name   string
		answer *decision.Answer
		want   string
	}{
		{"zero", score(0), "low"},
		{"just below the first threshold", score(0.349), "low"},
		{"on the first threshold", score(0.35), "medium"},
		{"between thresholds", score(0.5), "medium"},
		{"on the last threshold", score(0.65), "high"},
		{"maximum", score(1), "high"},
		{"no answer", nil, ""},
	}
	for _, c := range cases {
		if got := Effort(cfg, c.answer); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}

	cfg.Effort.Levels = []string{"low", "medium", "high", "xhigh"}
	cfg.Effort.Thresholds = []float64{0.2, 0.5, 0.8}
	for v, want := range map[float64]string{0.1: "low", 0.2: "medium", 0.79: "high", 0.8: "xhigh"} {
		if got := Effort(cfg, score(v)); got != want {
			t.Errorf("four levels, score %v: got %q, want %q", v, got, want)
		}
	}

	cfg.Effort.Levels, cfg.Effort.Thresholds = []string{"medium"}, nil
	if got := Effort(cfg, score(0.9)); got != "medium" {
		t.Errorf("single level: got %q", got)
	}
	cfg.Effort.Enabled = false
	if got := Effort(cfg, score(0.9)); got != "" {
		t.Errorf("disabled: got %q", got)
	}
}

// On a conversation's first turn nothing has been cached on any model yet, so a large
// context is no reason to refuse a downgrade.
func TestDecideFirstTurnIgnoresTheCacheGuard(t *testing.T) {
	cfg := config.Default()
	in := Input{Prompt: "x", Answer: answer("fast", 0.9), Current: "strong", Available: []string{"fast", "balanced", "strong"}, ContextTokens: 30000}
	if got := Decide(cfg, in); got.Tier != "strong" {
		t.Fatalf("later turns keep the guard: %+v", got)
	}
	in.FirstTurn = true
	if got := Decide(cfg, in); got != (Result{"fast", "classifier", true}) {
		t.Errorf("first turn: got %+v, want a downgrade to fast", got)
	}
	// Low confidence still refuses a downgrade on the first turn.
	in.Answer = answer("fast", 0.1)
	if got := Decide(cfg, in); got.Tier != "strong" {
		t.Errorf("first turn with low confidence: got %+v", got)
	}
}

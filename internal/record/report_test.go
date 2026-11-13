package record

import (
	"strings"
	"testing"
	"time"
)

func TestFormatExplanationEmptyAndManual(t *testing.T) {
	if got := FormatExplanation(nil); got != "d1-router: no routing decision has been recorded for this session." {
		t.Errorf("got %q", got)
	}
	if got := FormatExplanation(&Status{Manual: true}); got != "d1-router: routing is paused because you selected a model manually." {
		t.Errorf("got %q", got)
	}
}

func TestFormatExplanationFull(t *testing.T) {
	d := Decision{
		CLI: "claude", Prompt: "find out why the auth service deadlocks under load and fix it properly",
		Tier: "balanced", Model: "claude-sonnet-5-5", Reason: "low-confidence-capped", Recommended: "strong",
		Confidence: ptr(0.2), TaskComplexity: ptr(0.71), ReasoningRequired: ptr(0.8), ToolComplexity: ptr(0.333),
		ContextTokens: 4200, CurrentTier: "fast", LatencyMS: 140,
	}
	out := FormatExplanation(&Status{Decision: d})
	for _, want := range []string{
		"D1 Router", "find out why the auth service", "Current tier: fast", "Context tokens: 4200",
		"Task complexity     0.71", "Reasoning required  0.80", "Tool complexity     0.33",
		"Recommended tier: strong", "Selected model: claude-sonnet-5-5", "Confidence: 20%",
		"Decision: low confidence; upgrade capped",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("explanation lacks %q:\n%s", want, out)
		}
	}
	width := -1
	for _, line := range strings.Split(out, "\n") {
		if n := len([]rune(line)); width == -1 {
			width = n
		} else if n != width {
			t.Fatalf("box lines differ in width (%d vs %d): %q\n%s", n, width, line, out)
		}
	}
}

func TestFormatExplanationWithoutClassifier(t *testing.T) {
	out := FormatExplanation(&Status{Decision: Decision{
		Prompt: "x", Tier: "strong", Model: "claude-opus-5-5", Reason: "classifier-unavailable/no-change", CurrentTier: "strong",
	}})
	for _, want := range []string{"Task complexity     n/a", "Recommended tier: none", "Confidence: n/a", "Decision: classifier unavailable; held"} {
		if !strings.Contains(out, want) {
			t.Errorf("explanation lacks %q:\n%s", want, out)
		}
	}
}

func TestDecisionLabels(t *testing.T) {
	cases := map[string]string{
		"override":                                    "you named the model in the prompt",
		"override+unavailable":                        "you named the model in the prompt",
		"classifier-unavailable/no-change":            "classifier unavailable; held",
		"low-confidence-no-downgrade/no-change":       "low confidence; downgrade refused",
		"low-confidence-capped":                       "low confidence; upgrade capped",
		"downgrade-not-worth-cache-rebuild/no-change": "downgrade skipped to keep the prompt cache",
		"classifier+unavailable":                      "nearest available tier",
		"classifier":                                  "classifier recommendation",
		"classifier/no-change":                        "classifier recommendation",
	}
	for reason, want := range cases {
		if got := decisionLabel(reason); got != want {
			t.Errorf("decisionLabel(%q) = %q, want %q", reason, got, want)
		}
	}
}

func TestSummarize(t *testing.T) {
	var ds []Decision
	add := func(cli, tier, current, reason string, latency int64, conf *float64, cost float64) {
		ds = append(ds, Decision{CLI: cli, Tier: tier, CurrentTier: current, Reason: reason, LatencyMS: latency, Confidence: conf, Cost: cost})
	}
	add("claude", "fast", "strong", "classifier", 100, ptr(0.9), 0.00001)
	add("claude", "fast", "fast", "classifier/no-change", 200, ptr(0.8), 0.00001)
	add("claude", "balanced", "fast", "classifier", 300, ptr(0.7), 0.00001)
	add("claude", "strong", "balanced", "classifier", 400, ptr(0.6), 0.00001)
	add("codex", "strong", "strong", "classifier/no-change", 500, ptr(0.5), 0.00001)
	add("codex", "strong", "strong", "classifier-unavailable/no-change", 0, nil, 0)
	add("codex", "strong", "strong", "classifier-unavailable/no-change", 0, nil, 0)
	add("claude", "strong", "fast", "override", 0, nil, 0)
	add("claude", "balanced", "fast", "low-confidence-capped", 600, ptr(0.2), 0.00001)
	add("claude", "strong", "strong", "downgrade-not-worth-cache-rebuild/no-change", 1000, ptr(0.9), 0.00001)

	s := Summarize(ds)
	if s.Total != 10 || s.ClassifierFailures != 2 || s.Changed != 5 {
		t.Errorf("total %d, failures %d, changed %d", s.Total, s.ClassifierFailures, s.Changed)
	}
	if s.ByTier["fast"] != 2 || s.ByTier["balanced"] != 2 || s.ByTier["strong"] != 6 {
		t.Errorf("by tier = %v", s.ByTier)
	}
	if s.ByCLI["claude"] != 7 || s.ByCLI["codex"] != 3 {
		t.Errorf("by cli = %v", s.ByCLI)
	}
	if s.ByReason["classifier"] != 5 || s.ByReason["classifier-unavailable"] != 2 || s.ByReason["override"] != 1 ||
		s.ByReason["low-confidence-capped"] != 1 || s.ByReason["downgrade-not-worth-cache-rebuild"] != 1 {
		t.Errorf("by reason = %v", s.ByReason)
	}
	// Seven classified turns: latencies 100,200,300,400,500,600,1000.
	if s.LatencyP50MS != 400 || s.LatencyP95MS != 1000 {
		t.Errorf("p50 %d, p95 %d", s.LatencyP50MS, s.LatencyP95MS)
	}
	if diff := s.TotalCost - 0.00007; diff > 1e-12 || diff < -1e-12 {
		t.Errorf("total cost = %v", s.TotalCost)
	}
	if diff := s.MeanConfidence - (0.9+0.8+0.7+0.6+0.5+0.2+0.9)/7; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("mean confidence = %v", s.MeanConfidence)
	}

	out := FormatSummary(s)
	for _, want := range []string{"10 routed turns", "fast", "strong", "60%", "classifier-unavailable", "p50 400 ms", "p95 1000 ms", "$0.000070", "5 of 10"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}
}

func TestSummarizeEmpty(t *testing.T) {
	if got := FormatSummary(Summarize(nil)); got != "No routing decisions recorded yet." {
		t.Errorf("got %q", got)
	}
}

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	cases := map[string]time.Time{
		"7d":  now.Add(-7 * 24 * time.Hour),
		"12h": now.Add(-12 * time.Hour),
		"":    {},
	}
	for in, want := range cases {
		got, err := ParseSince(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("ParseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"week", "7", "-3d", "0x1h", "d"} {
		if _, err := ParseSince(bad, now); err == nil {
			t.Errorf("ParseSince(%q) should fail", bad)
		}
	}
}

func TestStatusLineShowsEffort(t *testing.T) {
	isolate(t)
	d := sample(1)
	d.Tier, d.Model, d.Effort = "strong", "claude-opus-5-5", "high"
	WriteDecision("s1", d)
	out := RenderStatusLine([]byte(statusInput), "")
	model, effort, conf := strings.Index(out, "claude-opus-5-5"), strings.Index(out, "high"), strings.Index(out, "p=0.82")
	if model < 0 || effort < model || conf < effort {
		t.Errorf("want model, then effort, then confidence: %q", out)
	}
	d.Effort = ""
	WriteDecision("s1", d)
	if out := RenderStatusLine([]byte(statusInput), ""); strings.Contains(out, "high") || strings.Contains(out, "unchanged") {
		t.Errorf("no routed effort should add nothing to the line: %q", out)
	}
}

func TestExplanationShowsEffort(t *testing.T) {
	d := Decision{Prompt: "x", Tier: "strong", Model: "claude-opus-5-5", Reason: "classifier", Effort: "high", CurrentTier: "strong"}
	if out := FormatExplanation(&Status{Decision: d}); !strings.Contains(out, "Selected effort: high") {
		t.Errorf("explanation lacks the effort:\n%s", out)
	}
	d.Effort = ""
	if out := FormatExplanation(&Status{Decision: d}); !strings.Contains(out, "Selected effort: unchanged (CLI setting)") {
		t.Errorf("explanation should say the CLI setting was kept:\n%s", out)
	}
}

func TestSummaryCountsEffort(t *testing.T) {
	ds := []Decision{
		{Tier: "strong", Effort: "high"}, {Tier: "strong", Effort: "high"},
		{Tier: "balanced", Effort: "low"}, {Tier: "fast"},
	}
	s := Summarize(ds)
	if s.ByEffort["high"] != 2 || s.ByEffort["low"] != 1 || s.ByEffort["unchanged"] != 1 {
		t.Errorf("by effort = %v", s.ByEffort)
	}
	out := FormatSummary(s)
	effort := strings.Index(out, "\nEffort\n")
	if effort < 0 || !strings.Contains(out[effort:], "high") || !strings.Contains(out[effort:], "unchanged") {
		t.Errorf("summary lacks an Effort section:\n%s", out)
	}
}

func TestExplanationNamesTheClassifier(t *testing.T) {
	d := Decision{Prompt: "x", Tier: "strong", Model: "m", Reason: "classifier", CurrentTier: "strong"}
	for classifier, want := range map[string]string{"jev": "Jev response", "decision-1": "Decision-1 response", "": "Classifier response"} {
		d.Classifier = classifier
		if out := FormatExplanation(&Status{Decision: d}); !strings.Contains(out, want) {
			t.Errorf("classifier %q: explanation lacks %q:\n%s", classifier, want, out)
		}
	}
}

func TestSummaryComparesClassifiers(t *testing.T) {
	ds := []Decision{
		{Tier: "fast", Classifier: "jev", LatencyMS: 300, Confidence: ptr(0.8), Cost: 0.00003, CostReported: true},
		{Tier: "fast", Classifier: "jev", LatencyMS: 320, Confidence: ptr(0.6), Cost: 0, CostReported: false},
		{Tier: "strong", Classifier: "decision-1", LatencyMS: 600, Confidence: ptr(1.0), Cost: 0.00002, CostReported: true},
		{Tier: "strong", Reason: "override"},
	}
	s := Summarize(ds)
	if s.ByClassifier["jev"] != 2 || s.ByClassifier["decision-1"] != 1 || s.ByClassifier["none"] != 1 {
		t.Errorf("by classifier = %v", s.ByClassifier)
	}
	if s.CostUnreported != 1 {
		t.Errorf("unreported cost turns = %d, want 1 (the override was never classified, so it does not count)", s.CostUnreported)
	}
	out := FormatSummary(s)
	section := strings.Index(out, "\nClassifier\n")
	if section < 0 {
		t.Fatalf("summary lacks a Classifier section:\n%s", out)
	}
	for _, want := range []string{"jev", "decision-1", "p50 300 ms", "p50 600 ms", "confidence 0.70", "confidence 1.00"} {
		if !strings.Contains(out[section:], want) {
			t.Errorf("classifier section lacks %q:\n%s", want, out[section:])
		}
	}
	if !strings.Contains(out, "$0.000050 (not reported for 1 turn)") {
		t.Errorf("cost line should flag the turn with no reported cost:\n%s", out)
	}
	all := Summarize(ds[:1])
	if out := FormatSummary(all); strings.Contains(out, "not reported") {
		t.Errorf("no caveat when every cost was reported:\n%s", out)
	}
}

func TestEffortNoneIsNotShownAsUnchanged(t *testing.T) {
	isolate(t)
	d := sample(1)
	d.Tier, d.Model, d.Effort = "fast", "claude-haiku-5-5", "none"
	WriteDecision("s1", d)
	if out := RenderStatusLine([]byte(statusInput), ""); strings.Contains(out, "none") {
		t.Errorf("the status line should simply omit an effort the tier does not take: %q", out)
	}
	out := FormatExplanation(&Status{Decision: d})
	if !strings.Contains(out, "Selected effort: none (tier takes no effort)") {
		t.Errorf("explanation should say the tier takes no effort:\n%s", out)
	}
	if s := Summarize([]Decision{d}); s.ByEffort["none"] != 1 || s.ByEffort["unchanged"] != 0 {
		t.Errorf("by effort = %v", s.ByEffort)
	}
}

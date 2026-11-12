package route

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/decision"
)

type fakeAsker struct {
	answer *decision.Answer
	err    error
	calls  int
	last   decision.Input
}

func (f *fakeAsker) Ask(_ context.Context, in decision.Input) (*decision.Answer, error) {
	f.calls++
	f.last = in
	return f.answer, f.err
}

func TestRouteHappyPath(t *testing.T) {
	asker := &fakeAsker{answer: &decision.Answer{
		Tier: "fast", Confidence: 0.9, HasConfidence: true,
		TaskComplexity: 0.1, ReasoningRequired: 0.2, ToolComplexity: 0.3,
		Latency: 140 * time.Millisecond, Cost: 0.00002,
	}}
	eng := &Engine{Cfg: config.Default(), Asker: asker}
	out := eng.Route(context.Background(), "claude", "sess", "rename foo", "strong", 1000)

	if out.Tier != "fast" || out.Model != "claude-haiku-5-5" || out.Reason != "classifier" {
		t.Errorf("outcome = %+v", out.Decision)
	}
	if out.Recommended != "fast" || out.Confidence == nil || *out.Confidence != 0.9 {
		t.Errorf("recommended/confidence = %q %v", out.Recommended, out.Confidence)
	}
	if out.TaskComplexity == nil || *out.TaskComplexity != 0.1 || *out.ToolComplexity != 0.3 {
		t.Errorf("scores not recorded")
	}
	if out.CLI != "claude" || out.Session != "sess" || out.Prompt != "rename foo" ||
		out.CurrentTier != "strong" || out.ContextTokens != 1000 || out.LatencyMS != 140 ||
		out.Cost != 0.00002 || out.At.IsZero() {
		t.Errorf("bookkeeping = %+v", out.Decision)
	}
	if out.Answer != asker.answer {
		t.Error("outcome should carry the raw answer")
	}
	wantTiers := "fast,balanced,strong"
	if got := strings.Join(asker.last.Tiers, ","); got != wantTiers || asker.last.CurrentTier != "strong" ||
		asker.last.ContextTokens != 1000 || asker.last.Prompt != "rename foo" {
		t.Errorf("asker input = %+v", asker.last)
	}
}

func TestRouteUsesCodexModels(t *testing.T) {
	eng := &Engine{Cfg: config.Default(), Asker: &fakeAsker{answer: &decision.Answer{Tier: "balanced"}}}
	if out := eng.Route(context.Background(), "codex", "", "x", "strong", 0); out.Model != "gpt-5.6-terra" {
		t.Errorf("model = %q", out.Model)
	}
}

func TestRouteClassifierFailureKeepsCurrent(t *testing.T) {
	var stderr bytes.Buffer
	eng := &Engine{Cfg: config.Default(), Asker: &fakeAsker{err: errors.New("boom")}, Stderr: &stderr}
	out := eng.Route(context.Background(), "claude", "s", "x", "balanced", 0)
	if out.Tier != "balanced" || out.Model != "claude-sonnet-5-5" ||
		!strings.HasPrefix(out.Reason, "classifier-unavailable") {
		t.Errorf("outcome = %+v", out.Decision)
	}
	if out.Recommended != "" || out.Confidence != nil {
		t.Errorf("no answer should mean no recommendation: %+v", out.Decision)
	}
	if stderr.Len() != 0 {
		t.Errorf("an ordinary failure should be silent, got %q", stderr.String())
	}
}

func TestRouteWarnsOnceAboutRejectedKey(t *testing.T) {
	var stderr bytes.Buffer
	eng := &Engine{Cfg: config.Default(), Asker: &fakeAsker{err: decision.ErrUnauthorized}, Stderr: &stderr}
	eng.Route(context.Background(), "claude", "s", "x", "strong", 0)
	eng.Route(context.Background(), "claude", "s", "y", "strong", 0)
	if n := strings.Count(stderr.String(), "OPENROUTER_API_KEY"); n != 1 {
		t.Errorf("key warning printed %d times: %q", n, stderr.String())
	}
	if strings.Contains(stderr.String(), "x") && strings.Contains(stderr.String(), "prompt") {
		t.Error("prompt text must not reach stderr")
	}
}

func TestRouteOverrideSkipsClassifier(t *testing.T) {
	asker := &fakeAsker{answer: &decision.Answer{Tier: "fast"}}
	eng := &Engine{Cfg: config.Default(), Asker: asker}
	out := eng.Route(context.Background(), "claude", "s", "use opus for this", "fast", 0)
	if asker.calls != 0 {
		t.Errorf("classifier called %d times for an explicit override", asker.calls)
	}
	if out.Tier != "strong" || out.Reason != "override" {
		t.Errorf("outcome = %+v", out.Decision)
	}
}

func TestRouteWithoutAsker(t *testing.T) {
	eng := &Engine{Cfg: config.Default()}
	out := eng.Route(context.Background(), "claude", "s", "x", "strong", 0)
	if out.Tier != "strong" || !strings.HasPrefix(out.Reason, "classifier-unavailable") {
		t.Errorf("outcome = %+v", out.Decision)
	}
}

func TestRouteChoosesEffort(t *testing.T) {
	ask := func(tier string, reasoning float64) *fakeAsker {
		return &fakeAsker{answer: &decision.Answer{Tier: tier, Confidence: 0.9, HasConfidence: true, ReasoningRequired: reasoning}}
	}
	route := func(asker Asker, cli, prompt string) Outcome {
		eng := &Engine{Cfg: config.Default(), Asker: asker}
		return eng.Route(context.Background(), cli, "s", prompt, "strong", 0)
	}
	if out := route(ask("strong", 0.8), "claude", "hard problem"); out.Effort != "high" {
		t.Errorf("effort = %q, want high", out.Effort)
	}
	if out := route(ask("balanced", 0.1), "claude", "easy"); out.Effort != "low" {
		t.Errorf("effort = %q, want low", out.Effort)
	}
	if out := route(ask("fast", 0.8), "claude", "x"); out.Effort != "" {
		t.Errorf("effort = %q; the fast Claude tier does not accept effort, so none would be sent", out.Effort)
	}
	if out := route(ask("fast", 0.8), "codex", "x"); out.Effort != "high" {
		t.Errorf("effort = %q; the per-tier effort flag is Claude-specific", out.Effort)
	}
	if out := route(&fakeAsker{err: errors.New("boom")}, "claude", "x"); out.Effort != "" {
		t.Errorf("effort = %q; no classifier answer means the CLI's own effort is kept", out.Effort)
	}
	if out := route(ask("fast", 0.8), "claude", "use opus for this"); out.Effort != "" {
		t.Errorf("effort = %q; an override skips the classifier, so there is no score to map", out.Effort)
	}
}

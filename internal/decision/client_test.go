package decision

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/8prct/decision1-router/internal/config"
)

const sampleResponse = `{
  "id": "gen-dec-1",
  "model": "microsoft/microsoft-decision-1",
  "provider": "Microsoft",
  "answers": {
    "tier": {
      "type": "choice",
      "choice": "balanced",
      "probabilities": {"fast": 0.1, "balanced": 0.8, "strong": 0.1},
      "confidence": 0.67
    },
    "task_complexity": {"type": "score", "score": 4.5, "confidence": 0.9},
    "reasoning_required": {"type": "score", "score": 9, "confidence": 0.9},
    "tool_complexity": {"type": "score", "score": 0, "confidence": 0.9}
  },
  "usage": {"input_tokens": 476, "output_tokens": 70, "cost": 0.00002}
}`

var sampleInput = Input{
	Prompt:        "rename foo to bar",
	CurrentTier:   "strong",
	ContextTokens: 1234,
	Tiers:         []string{"fast", "balanced", "strong"},
}

// serve starts a fake Decisions endpoint and returns a client pointed at it.
// target is a classifier target pointing at a fake endpoint.
func target(url string) config.Target {
	return config.Target{
		Name: "decision-1", Label: "Decision-1", Provider: "OpenRouter",
		Model: "microsoft/microsoft-decision-1", Endpoint: url, Key: "test-key", KeyName: "OPENROUTER_API_KEY",
	}
}

// serve starts a fake Decisions endpoint and returns a client pointed at it.
func serve(t *testing.T, h http.HandlerFunc) (*Client, *config.Config) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cfg := config.Default()
	return New(cfg, target(srv.URL)), cfg
}

func TestBuildRequestShape(t *testing.T) {
	req := BuildRequest(config.Default(), "microsoft/microsoft-decision-1", sampleInput)
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Model string
		State struct {
			Request string
			Session struct {
				CurrentTier   string `json:"current_tier"`
				ContextTokens int    `json:"context_tokens"`
			}
		}
		Questions map[string]struct {
			Type         string
			Instructions string
			Criteria     json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Model != "microsoft/microsoft-decision-1" {
		t.Errorf("model = %q", got.Model)
	}
	if got.State.Request != sampleInput.Prompt || got.State.Session.ContextTokens != 1234 ||
		got.State.Session.CurrentTier != "strong" {
		t.Errorf("state = %+v", got.State)
	}
	tier := got.Questions["tier"]
	if tier.Type != "choice" || tier.Instructions == "" {
		t.Errorf("tier question = %+v", tier)
	}
	var criteria map[string]json.RawMessage
	if err := json.Unmarshal(tier.Criteria, &criteria); err != nil {
		t.Fatal(err)
	}
	if len(criteria) != 3 || criteria["fast"] == nil || criteria["balanced"] == nil || criteria["strong"] == nil {
		t.Errorf("tier criteria keys = %v", criteria)
	}
	for _, name := range []string{"task_complexity", "reasoning_required", "tool_complexity"} {
		q := got.Questions[name]
		var levels []string
		if q.Type != "score" || json.Unmarshal(q.Criteria, &levels) != nil || len(levels) != 10 {
			t.Errorf("%s question = %+v", name, q)
		}
	}
}

func TestAskParsesAnswer(t *testing.T) {
	client, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, sampleResponse)
	})
	a, err := client.Ask(context.Background(), sampleInput)
	if err != nil {
		t.Fatal(err)
	}
	if a.Tier != "balanced" || !a.HasConfidence || a.Confidence != 0.67 {
		t.Errorf("answer = %+v", a)
	}
	if a.Probabilities["balanced"] != 0.8 {
		t.Errorf("probabilities = %v", a.Probabilities)
	}
	if a.TaskComplexity != 0.5 || a.ReasoningRequired != 1 || a.ToolComplexity != 0 {
		t.Errorf("scores = %v %v %v", a.TaskComplexity, a.ReasoningRequired, a.ToolComplexity)
	}
	if a.Cost != 0.00002 || a.InputTokens != 476 {
		t.Errorf("usage = %v %v", a.Cost, a.InputTokens)
	}
}

func TestAskSendsBearerAndModel(t *testing.T) {
	var auth, contentType, model, method string
	client, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		auth, contentType, method = r.Header.Get("Authorization"), r.Header.Get("Content-Type"), r.Method
		var body struct{ Model string }
		json.NewDecoder(r.Body).Decode(&body)
		model = body.Model
		io.WriteString(w, sampleResponse)
	})
	if _, err := client.Ask(context.Background(), sampleInput); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer test-key" || contentType != "application/json" || method != "POST" ||
		model != "microsoft/microsoft-decision-1" {
		t.Errorf("auth=%q content-type=%q method=%q model=%q", auth, contentType, method, model)
	}
}

func TestAskMissingConfidence(t *testing.T) {
	client, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"answers":{"tier":{"type":"choice","choice":"fast"}}}`)
	})
	a, err := client.Ask(context.Background(), sampleInput)
	if err != nil {
		t.Fatal(err)
	}
	if a.Tier != "fast" || a.HasConfidence {
		t.Errorf("answer = %+v", a)
	}
}

func TestAskWrongAnswerTypeErrors(t *testing.T) {
	for name, body := range map[string]string{
		"wrong type":  `{"answers":{"tier":{"type":"score","score":1}}}`,
		"missing key": `{"answers":{}}`,
		"not json":    `<html>`,
	} {
		client, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
		if _, err := client.Ask(context.Background(), sampleInput); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestAskRetriesOnceOn500(t *testing.T) {
	var hits atomic.Int32
	client, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(500)
			return
		}
		io.WriteString(w, sampleResponse)
	})
	if _, err := client.Ask(context.Background(), sampleInput); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 {
		t.Errorf("hits = %d", hits.Load())
	}
}

func TestAskGivesUpAfterMaxRetries(t *testing.T) {
	var hits atomic.Int32
	client, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(503)
	})
	if _, err := client.Ask(context.Background(), sampleInput); err == nil {
		t.Fatal("want error")
	}
	if hits.Load() != 2 {
		t.Errorf("hits = %d, want 2 (one attempt plus one retry)", hits.Load())
	}
}

func TestAskDeadline(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()
	defer close(release)
	cfg := config.Default()
	cfg.Classifier.DeadlineMS = 200
	started := time.Now()
	_, err := New(cfg, target(srv.URL)).Ask(context.Background(), sampleInput)
	if err == nil {
		t.Fatal("want error")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Errorf("took %v, want under 1s", elapsed)
	}
}

func TestAsk401ReturnsErrUnauthorized(t *testing.T) {
	var hits atomic.Int32
	client, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(401)
	})
	_, err := client.Ask(context.Background(), sampleInput)
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err = %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("hits = %d, a rejected key must not be retried", hits.Load())
	}
}

func TestAskSendsTargetModelAndKey(t *testing.T) {
	var auth, model string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		var body struct{ Model string }
		json.NewDecoder(r.Body).Decode(&body)
		model = body.Model
		io.WriteString(w, sampleResponse)
	}))
	defer srv.Close()
	jev := config.Target{Name: "jev", Label: "Jev", Provider: "TypeSafe", Model: "jev-latest", Endpoint: srv.URL, Key: "ts-key", KeyName: "JEV_API_KEY"}
	if _, err := New(config.Default(), jev).Ask(context.Background(), sampleInput); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer ts-key" || model != "jev-latest" {
		t.Errorf("auth = %q, model = %q; both must come from the target", auth, model)
	}
}

// TypeSafe's own API reports the exact build, adds a legend to score answers, and has no
// cost in usage.
const typeSafeResponse = `{
  "model": "jev-1.13.0",
  "answers": {
    "tier": {"type": "choice", "choice": "strong", "confidence": 0.71,
             "probabilities": {"fast": 0.05, "balanced": 0.2, "strong": 0.75}},
    "task_complexity": {"type": "score", "score": 4.5, "confidence": 0.8,
             "legend": {"0": "None", "9": "Extreme"}, "probabilities": {"4": 0.5, "5": 0.5}},
    "reasoning_required": {"type": "score", "score": 9, "confidence": 0.8},
    "tool_complexity": {"type": "score", "score": 0, "confidence": 0.8}
  },
  "usage": {"input_tokens": 512, "output_tokens": 64}
}`

func TestAskParsesTypeSafeResponse(t *testing.T) {
	client, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, typeSafeResponse) })
	a, err := client.Ask(context.Background(), sampleInput)
	if err != nil {
		t.Fatal(err)
	}
	if a.Tier != "strong" || !a.HasConfidence || a.Confidence != 0.71 || a.Probabilities["strong"] != 0.75 {
		t.Errorf("answer = %+v", a)
	}
	if a.TaskComplexity != 0.5 || a.ReasoningRequired != 1 || a.ToolComplexity != 0 {
		t.Errorf("scores = %v %v %v", a.TaskComplexity, a.ReasoningRequired, a.ToolComplexity)
	}
	if a.Cost != 0 || a.CostReported || a.InputTokens != 512 {
		t.Errorf("cost %v reported %v tokens %d; a response without usage.cost must say so", a.Cost, a.CostReported, a.InputTokens)
	}
}

func TestAskReportsCostWhenPresent(t *testing.T) {
	client, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, sampleResponse) })
	a, err := client.Ask(context.Background(), sampleInput)
	if err != nil || !a.CostReported || a.Cost != 0.00002 {
		t.Errorf("cost %v reported %v, err %v", a.Cost, a.CostReported, err)
	}
}

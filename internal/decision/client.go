// Package decision asks Microsoft-Decision-1 (through OpenRouter's Decisions API) which tier
// a prompt needs.
package decision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/8prct/decision1-router/internal/config"
)

// ErrUnauthorized means OpenRouter rejected the API key.
var ErrUnauthorized = errors.New("OpenRouter rejected the API key")

type Input struct {
	Prompt        string
	CurrentTier   string
	ContextTokens int
	Tiers         []string // tiers the classifier may choose between
}

type Answer struct {
	Tier          string
	Confidence    float64
	HasConfidence bool
	Probabilities map[string]float64
	// Each score is normalised to 0..1 over the complexity scale.
	TaskComplexity, ReasoningRequired, ToolComplexity float64
	Latency                                           time.Duration
	Cost                                              float64
	InputTokens                                       int
}

type Client struct {
	cfg  *config.Config
	key  string
	http *http.Client
}

func New(cfg *config.Config, apiKey string) *Client {
	return &Client{cfg: cfg, key: apiKey, http: &http.Client{}}
}

// BuildRequest is the Decisions API body for one routing question.
func BuildRequest(cfg *config.Config, in Input) map[string]any {
	criteria := map[string]any{}
	for _, name := range in.Tiers {
		tier := cfg.Tiers[name]
		criteria[name] = map[string]any{"what": tier.What, "signals": tier.Signals, "not_for": tier.NotFor}
	}
	score := func(instructions string) map[string]any {
		return map[string]any{"type": "score", "instructions": instructions, "criteria": config.ComplexityScale}
	}
	return map[string]any{
		"model": cfg.Classifier.Decision1Model,
		"state": map[string]any{
			"request": in.Prompt,
			"session": map[string]any{"current_tier": in.CurrentTier, "context_tokens": in.ContextTokens},
		},
		"questions": map[string]any{
			"tier":               map[string]any{"type": "choice", "instructions": cfg.Questions.Tier, "criteria": criteria},
			"task_complexity":    score(cfg.Questions.TaskComplexity),
			"reasoning_required": score(cfg.Questions.ReasoningRequired),
			"tool_complexity":    score(cfg.Questions.ToolComplexity),
		},
	}
}

type rawAnswer struct {
	Type          string             `json:"type"`
	Choice        string             `json:"choice"`
	Score         float64            `json:"score"`
	Probabilities map[string]float64 `json:"probabilities"`
	Confidence    *float64           `json:"confidence"`
}

type rawResponse struct {
	Answers map[string]rawAnswer `json:"answers"`
	Usage   struct {
		InputTokens int     `json:"input_tokens"`
		Cost        float64 `json:"cost"`
	} `json:"usage"`
}

// Ask classifies one prompt. It honours the configured per-attempt timeout, retry count and
// overall deadline, and never retries a rejected key.
func (c *Client) Ask(ctx context.Context, in Input) (*Answer, error) {
	started := time.Now()
	body, err := json.Marshal(BuildRequest(c.cfg, in))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.cfg.Classifier.DeadlineMS)*time.Millisecond)
	defer cancel()

	var lastErr error
	for attempt := 0; attempt <= c.cfg.Classifier.MaxRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, fmt.Errorf("classifier deadline exceeded: %w", lastErr)
			case <-time.After(150 * time.Millisecond):
			}
		}
		raw, retry, err := c.attempt(ctx, body)
		if err == nil {
			answer, err := parse(raw)
			if err != nil {
				return nil, err
			}
			answer.Latency = time.Since(started)
			return answer, nil
		}
		lastErr = err
		if !retry || ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
}

// attempt makes one HTTP call. retry reports whether the failure is worth another attempt.
func (c *Client) attempt(ctx context.Context, body []byte) (raw []byte, retry bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.cfg.Classifier.TimeoutMS)*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.Classifier.OpenRouterEndpoint, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()
	raw, err = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, true, err
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, false, fmt.Errorf("%w (HTTP %d)", ErrUnauthorized, resp.StatusCode)
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return nil, true, fmt.Errorf("classifier returned HTTP %d", resp.StatusCode)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return nil, false, fmt.Errorf("classifier returned HTTP %d: %s", resp.StatusCode, snippet(raw))
	}
	return raw, false, nil
}

func snippet(raw []byte) string {
	if len(raw) > 200 {
		raw = raw[:200]
	}
	return string(raw)
}

func parse(raw []byte) (*Answer, error) {
	var resp rawResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("classifier returned invalid JSON: %w", err)
	}
	tier, ok := resp.Answers["tier"]
	if !ok || tier.Type != "choice" || tier.Choice == "" {
		return nil, errors.New("classifier response has no choice answer for the tier question")
	}
	answer := &Answer{
		Tier:          tier.Choice,
		Probabilities: tier.Probabilities,
		Cost:          resp.Usage.Cost,
		InputTokens:   resp.Usage.InputTokens,
	}
	if tier.Confidence != nil {
		answer.Confidence, answer.HasConfidence = *tier.Confidence, true
	}
	max := float64(len(config.ComplexityScale) - 1)
	score := func(name string) float64 {
		if a, ok := resp.Answers[name]; ok && a.Type == "score" {
			return a.Score / max
		}
		return 0
	}
	answer.TaskComplexity = score("task_complexity")
	answer.ReasoningRequired = score("reasoning_required")
	answer.ToolComplexity = score("tool_complexity")
	return answer, nil
}

// Warm opens a connection to the classifier host in the background so the first routed turn
// does not pay for the TLS handshake. Failures are ignored.
func (c *Client) Warm() {
	u, err := url.Parse(c.cfg.Classifier.OpenRouterEndpoint)
	if err != nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, u.Scheme+"://"+u.Host+"/", nil)
		if err != nil {
			return
		}
		if resp, err := c.http.Do(req); err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
}

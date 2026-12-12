// Package route combines the classifier and the policy into one routing call.
package route

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/decision"
	"github.com/8prct/decision1-router/internal/models"
	"github.com/8prct/decision1-router/internal/policy"
	"github.com/8prct/decision1-router/internal/record"
)

type Asker interface {
	Ask(context.Context, decision.Input) (*decision.Answer, error)
}

type Engine struct {
	Cfg    *config.Config
	Asker  Asker     // nil means no classifier is configured
	Stderr io.Writer // where the one-time rejected-key warning goes; nil discards it
	// Target is the classifier the Asker talks to; it names the classifier on each decision
	// and the provider and key variable in the rejected-key warning.
	Target config.Target
	// Models lists the models each CLI's account offers. With models.follow_latest on, a
	// tier runs on the newest listed model of its family; nil means no list is known.
	Models *models.Catalog

	warnKey sync.Once
}

type Outcome struct {
	record.Decision
	Answer *decision.Answer // nil when the classifier was skipped or failed
	Err    error            // why the classifier gave no answer, if it was asked
}

// Route decides the tier for one fresh user turn. It never fails: a classifier that is
// missing, slow, down or rejecting the key leaves the turn on the current tier. It does not
// record anything; callers publish the outcome if they want it kept.
func (e *Engine) Route(ctx context.Context, cli, session, prompt, current string, contextTokens int) Outcome {
	return e.route(ctx, cli, session, prompt, current, contextTokens, false)
}

// RouteFirstTurn is Route for a conversation's first routed turn, when no prompt cache has
// been built on any model and so the cache guard has nothing to protect. A new session can
// already carry tens of thousands of tokens of instructions and tool definitions; without
// this, such a session could never be routed down.
func (e *Engine) RouteFirstTurn(ctx context.Context, cli, session, prompt, current string, contextTokens int) Outcome {
	return e.route(ctx, cli, session, prompt, current, contextTokens, true)
}

func (e *Engine) route(ctx context.Context, cli, session, prompt, current string, contextTokens int, firstTurn bool) Outcome {
	available := e.Cfg.Available()
	out := Outcome{Decision: record.Decision{
		At: time.Now(), CLI: cli, Session: session, Prompt: prompt,
		CurrentTier: current, ContextTokens: contextTokens,
	}}

	// An explicit "use opus" needs no classification, so it costs no latency.
	if e.Asker != nil && policy.DetectOverride(e.Cfg, prompt) == "" {
		answer, err := e.Asker.Ask(ctx, decision.Input{
			Prompt: prompt, CurrentTier: current, ContextTokens: contextTokens, Tiers: available,
		})
		out.Classifier = e.Target.Name
		if err != nil {
			out.Err = err
			if errors.Is(err, decision.ErrUnauthorized) && e.Stderr != nil {
				e.warnKey.Do(func() {
					who, key := e.Target.Provider, e.Target.KeyName
					if who == "" || key == "" {
						who, key = "The classifier provider", "the API key"
					}
					fmt.Fprintf(e.Stderr, "[d1] %s rejected %s; routing is off and turns stay on the current model\n", who, key)
				})
			}
		} else if answer != nil {
			out.Answer = answer
			out.Recommended = answer.Tier
			if answer.HasConfidence {
				out.Confidence = &answer.Confidence
			}
			out.TaskComplexity = &answer.TaskComplexity
			out.ReasoningRequired = &answer.ReasoningRequired
			out.ToolComplexity = &answer.ToolComplexity
			out.LatencyMS = answer.Latency.Milliseconds()
			out.Cost = answer.Cost
			out.CostReported = answer.CostReported
		}
	}

	result := policy.Decide(e.Cfg, policy.Input{
		Prompt: prompt, Answer: out.Answer, Current: current,
		Available: available, ContextTokens: contextTokens, FirstTurn: firstTurn,
	})
	out.Tier, out.Reason = result.Tier, result.Reason
	out.Model = e.ModelFor(cli, result.Tier)
	// The proxies overwrite this with the level actually sent; here it is the level that
	// would be sent, so a Claude tier that does not accept effort reports none.
	out.Effort = policy.Effort(e.Cfg, out.Answer)
	if cli == "claude" && !e.Cfg.Tiers[result.Tier].Effort {
		out.Effort = ""
	}
	return out
}

// ModelFor is the model a tier runs on for "claude" or "codex": the configured model, or,
// with models.follow_latest on, the newest listed model of the same family.
func (e *Engine) ModelFor(cli, tier string) string {
	configured := e.Cfg.ModelFor(cli, tier)
	if !e.Cfg.Models.FollowLatest {
		return configured
	}
	return e.Models.Newest(cli, configured)
}

// SetModels records the models a CLI's account offers, saves them for the next launch,
// and returns one line per tier whose model the list moves to a newer one.
func (e *Engine) SetModels(cli string, ids []string) []string {
	if e.Models == nil || len(ids) == 0 {
		return nil
	}
	e.Models.Set(cli, ids)
	e.Models.Save(record.ModelsPath())
	if !e.Cfg.Models.FollowLatest {
		return nil
	}
	var moved []string
	for _, tier := range config.TierNames {
		configured := e.Cfg.ModelFor(cli, tier)
		if newest := e.Models.Newest(cli, configured); newest != configured {
			moved = append(moved, fmt.Sprintf("%s %s: %s -> %s (newest listed)", cli, tier, configured, newest))
		}
	}
	return moved
}

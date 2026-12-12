package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/decision"
	"github.com/8prct/decision1-router/internal/launch"
	"github.com/8prct/decision1-router/internal/record"
	"github.com/8prct/decision1-router/internal/route"
)

// runRoute shows how one prompt would be routed. It writes nothing to the status directory
// or the decision log, so trying out config changes leaves the stats clean.
func runRoute(choice string, args []string) int {
	fs := flag.NewFlagSet("route", flag.ContinueOnError)
	current := fs.String("current", "", "tier currently in use (default: policy.default_tier)")
	contextTokens := fs.Int("context", 0, "approximate conversation size in tokens")
	cli := fs.String("cli", "claude", "which CLI's models to map tiers to: claude or codex")
	asJSON := fs.Bool("json", false, "print the decision as JSON")
	classifier := fs.String("classifier", "", "classifier to ask: auto, decision-1 or jev (default: config)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	prompt := strings.Join(fs.Args(), " ")
	if strings.TrimSpace(prompt) == "" {
		fmt.Fprintln(os.Stderr, `usage: d1 route [--classifier auto|decision-1|jev] [--current tier] [--context n] [--cli claude|codex] [--json] "<prompt>"`)
		return 2
	}
	if *classifier != "" {
		if !config.ValidChoice(*classifier) {
			fmt.Fprintf(os.Stderr, "d1: unknown classifier %q; choose one of %s\n", *classifier, strings.Join(config.ClassifierNames, ", "))
			return 2
		}
		choice = *classifier
	}
	if *cli != "claude" && *cli != "codex" {
		fmt.Fprintln(os.Stderr, "d1: --cli must be claude or codex")
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "d1: %v\n", err)
		return 1
	}
	if *current == "" {
		*current = cfg.Policy.DefaultTier
	}
	if config.Rank(*current) < 0 {
		fmt.Fprintf(os.Stderr, "d1: --current must be one of %s\n", strings.Join(config.TierNames, ", "))
		return 2
	}
	target, err := cfg.Resolve(choice, config.LoadKeys())
	if err != nil {
		fmt.Fprintf(os.Stderr, "d1: %v (keys are read from the environment and ~/.config/d1-router/env)\n", err)
		return 1
	}

	eng := &route.Engine{Cfg: cfg, Asker: decision.New(cfg, target), Stderr: os.Stderr, Target: target,
		Models: launch.Models(record.ModelsPath())}
	out := eng.Route(context.Background(), *cli, "", prompt, *current, *contextTokens)

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		enc.Encode(out.Decision)
	} else {
		fmt.Printf("classifier:  %s (%s, %s)\n", target.Name, target.Provider, target.Model)
		printOutcome(cfg, out)
	}
	if out.Err != nil {
		fmt.Fprintf(os.Stderr, "d1: classifier gave no answer: %v\n", out.Err)
		return 1
	}
	return 0
}

func printOutcome(cfg *config.Config, out route.Outcome) {
	fmt.Printf("tier:        %s\n", out.Tier)
	fmt.Printf("model:       %s\n", out.Model)
	fmt.Printf("effort:      %s\n", effortLine(cfg, out))
	fmt.Printf("reason:      %s\n", out.Reason)
	fmt.Printf("current:     %s\n", out.CurrentTier)
	a := out.Answer
	if a == nil {
		return
	}
	fmt.Printf("recommended: %s\n", a.Tier)
	if a.HasConfidence {
		fmt.Printf("confidence:  %.2f (min_confidence %.2f)\n", a.Confidence, cfg.Policy.MinConfidence)
	} else {
		fmt.Println("confidence:  not reported")
	}
	if len(a.Probabilities) > 0 {
		parts := []string{}
		for _, name := range config.TierNames {
			if p, ok := a.Probabilities[name]; ok {
				parts = append(parts, fmt.Sprintf("%s %.2f", name, p))
			}
		}
		fmt.Printf("probability: %s\n", strings.Join(parts, " | "))
	}
	fmt.Printf("scores:      task %.2f | reasoning %.2f | tools %.2f\n",
		a.TaskComplexity, a.ReasoningRequired, a.ToolComplexity)
	fmt.Printf("latency:     %d ms\n", a.Latency.Milliseconds())
	if a.CostReported {
		fmt.Printf("cost:        $%.6f (%d input tokens)\n", a.Cost, a.InputTokens)
	} else {
		fmt.Printf("cost:        not reported (%d input tokens)\n", a.InputTokens)
	}
}

// effortLine describes the effort that would be sent and how it was arrived at.
func effortLine(cfg *config.Config, out route.Outcome) string {
	switch {
	case !cfg.Effort.Enabled:
		return "unchanged (effort routing is off)"
	case out.Answer == nil && out.Err == nil:
		return "unchanged (the prompt named a model, so the classifier was skipped)"
	case out.Answer == nil:
		return "unchanged (no classifier answer; the CLI's setting is kept)"
	case out.Effort == "":
		return fmt.Sprintf("none (the %s tier does not accept effort)", out.Tier)
	}
	thresholds := make([]string, len(cfg.Effort.Thresholds))
	for i, t := range cfg.Effort.Thresholds {
		thresholds[i] = fmt.Sprintf("%.2f", t)
	}
	return fmt.Sprintf("%s (reasoning %.2f; thresholds %s)", out.Effort, out.Answer.ReasoningRequired, strings.Join(thresholds, ", "))
}

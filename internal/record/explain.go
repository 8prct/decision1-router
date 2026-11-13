package record

import (
	"fmt"
	"strings"
)

const boxWidth = 58 // inner width, excluding the border

func row(text string) string {
	runes := []rune(text)
	if len(runes) > boxWidth-2 {
		runes = runes[:boxWidth-2]
	}
	return "│ " + string(runes) + strings.Repeat(" ", boxWidth-2-len(runes)) + " │"
}

// wrapped breaks text over as many rows as it needs, on spaces.
func wrapped(text string) []string {
	var lines []string
	for _, word := range strings.Fields(text) {
		if n := len(lines); n > 0 && len([]rune(lines[n-1]))+1+len([]rune(word)) <= boxWidth-2 {
			lines[n-1] += " " + word
		} else {
			lines = append(lines, word)
		}
	}
	rows := make([]string, len(lines))
	for i, line := range lines {
		rows[i] = row(line)
	}
	return rows
}

func metric(v *float64) string {
	if v == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.2f", *v)
}

// decisionLabel says in plain words why the turn ended up where it did.
func decisionLabel(reason string) string {
	switch {
	case strings.Contains(reason, "override"):
		return "you named the model in the prompt"
	case strings.Contains(reason, "classifier-unavailable"):
		return "classifier unavailable; held"
	case strings.Contains(reason, "low-confidence-no-downgrade"):
		return "low confidence; downgrade refused"
	case strings.Contains(reason, "low-confidence-capped"):
		return "low confidence; upgrade capped"
	case strings.Contains(reason, "cache-rebuild"):
		return "downgrade skipped to keep the prompt cache"
	case strings.Contains(reason, "+unavailable"):
		return "nearest available tier"
	}
	return "classifier recommendation"
}

// classifierLabel is the display name of the classifier that was asked.
func classifierLabel(name string) string {
	switch name {
	case "decision-1":
		return "Decision-1"
	case "jev":
		return "Jev"
	}
	return "Classifier"
}

// effortLabel names the routed effort, or says that the CLI's own setting was kept.
func effortLabel(effort string) string {
	switch effort {
	case "":
		return "unchanged (CLI setting)"
	case EffortNone:
		return "none (tier takes no effort)"
	}
	return effort
}

// FormatExplanation describes the latest routing decision of a session.
func FormatExplanation(s *Status) string {
	if s == nil {
		return "d1-router: no routing decision has been recorded for this session."
	}
	if s.Manual {
		return "d1-router: routing is paused because you selected a model manually."
	}
	orNone := func(v string) string {
		if v == "" {
			return "none"
		}
		return v
	}
	confidence := "n/a"
	if s.Confidence != nil {
		confidence = fmt.Sprintf("%.0f%%", *s.Confidence*100)
	}
	prompt := s.Prompt
	if prompt == "" {
		prompt = "not recorded"
	}
	border := strings.Repeat("─", boxWidth)
	lines := []string{"┌" + border + "┐", row("D1 Router"), row(""), row("Request")}
	lines = append(lines, wrapped("Prompt: "+prompt)...)
	lines = append(lines,
		row("Current tier: "+orNone(s.CurrentTier)),
		row(fmt.Sprintf("Context tokens: %d", s.ContextTokens)),
		row(""),
		row(classifierLabel(s.Classifier)+" response"),
		row("Task complexity     "+metric(s.TaskComplexity)),
		row("Reasoning required  "+metric(s.ReasoningRequired)),
		row("Tool complexity     "+metric(s.ToolComplexity)),
		row("Recommended tier: "+orNone(s.Recommended)),
		row("Confidence: "+confidence),
		row(""),
		row("Selected tier: "+orNone(s.Tier)),
		row("Selected model: "+orNone(s.Model)),
		row("Selected effort: "+effortLabel(s.Effort)),
		row("Decision: "+decisionLabel(s.Reason)),
		"└"+border+"┘",
	)
	return strings.Join(lines, "\n")
}

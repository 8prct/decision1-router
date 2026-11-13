package record

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	dim   = "\x1b[2m"
	reset = "\x1b[0m"
)

var tierColor = map[string]string{
	"fast": "\x1b[32m", "balanced": "\x1b[36m", "strong": "\x1b[35m", "long": "\x1b[33m",
}

// chainTimeout bounds the user's own status-line command so a slow one cannot stall ours.
const chainTimeout = 2 * time.Second

// RenderStatusLine builds the Claude Code status line from the session JSON Claude Code
// pipes on stdin. A status line replaces Claude Code's footer hints, so the directory and
// context use are echoed too. If chain is set it is the status-line command the user had
// configured; it is run with the same stdin and its output follows on the next line.
func RenderStatusLine(stdin []byte, chain string) string {
	var input struct {
		SessionID string `json:"session_id"`
		Cwd       string `json:"cwd"`
		Model     struct {
			DisplayName string `json:"display_name"`
		} `json:"model"`
		Workspace struct {
			CurrentDir string `json:"current_dir"`
		} `json:"workspace"`
		ContextWindow struct {
			UsedPercentage float64 `json:"used_percentage"`
		} `json:"context_window"`
	}
	json.Unmarshal(stdin, &input) // malformed input still gets a usable line

	routed := dim + "d1: waiting for first prompt" + reset
	if status := ReadStatus(input.SessionID); status != nil {
		switch {
		case status.Manual:
			// The user picked this model with /model, so show their choice, not a tier.
			routed = strings.TrimRight(dim+"⏸ manual"+reset+" "+input.Model.DisplayName, " ")
		default:
			name := status.Model
			if name == "" {
				name = status.Tier
			}
			routed = tierColor[status.Tier] + name + reset
			if status.Effort != "" && status.Effort != EffortNone {
				routed += fmt.Sprintf(" %s·%s %s", dim, reset, status.Effort)
			}
			if status.Confidence != nil {
				routed += fmt.Sprintf(" %s(p=%.2f)%s", dim, *status.Confidence, reset)
			}
			// Only name the reason when routing declined to do the obvious thing, so the
			// common case stays short and the interesting case explains itself.
			reason, _, _ := strings.Cut(status.Reason, "/")
			if reason != "" && reason != "classifier" && !strings.Contains(reason, "override") {
				routed += fmt.Sprintf(" %s(%s)%s", dim, reason, reset)
			}
		}
	}

	dir := input.Workspace.CurrentDir
	if dir == "" {
		dir = input.Cwd
	}
	line := routed
	if dir != "" {
		line += fmt.Sprintf(" %s·%s %s", dim, reset, filepath.Base(dir))
	}
	line += fmt.Sprintf(" %s· %d%% context%s", dim, int(math.Round(input.ContextWindow.UsedPercentage)), reset)

	if extra := runChain(chain, stdin); extra != "" {
		line += "\n" + extra
	}
	return line
}

func runChain(command string, stdin []byte) string {
	if strings.TrimSpace(command) == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), chainTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Stdin = bytes.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout = &out
	// Without this, a grandchild holding the pipe open would keep Wait blocked past the kill.
	cmd.WaitDelay = 200 * time.Millisecond
	if err := cmd.Run(); err != nil && ctx.Err() != nil {
		return ""
	}
	return strings.TrimRight(out.String(), "\n")
}

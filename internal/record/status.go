// Package record publishes routing decisions: a per-session status file for the status line
// and explain command, and an append-only log for stats.
package record

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Decision is one routed turn.
type Decision struct {
	At      time.Time `json:"at"`
	CLI     string    `json:"cli,omitempty"`
	Session string    `json:"session,omitempty"`
	Prompt  string    `json:"prompt,omitempty"`
	Tier    string    `json:"tier,omitempty"`
	Model   string    `json:"model,omitempty"`
	Reason  string    `json:"reason,omitempty"`
	// Effort is the effort level the router sent, "" when it left the CLI's own setting.
	Effort string `json:"effort,omitempty"`
	// Recommended is the classifier's raw tier before policy, "" when it gave none.
	Recommended       string   `json:"recommended,omitempty"`
	Confidence        *float64 `json:"confidence,omitempty"`
	TaskComplexity    *float64 `json:"task_complexity,omitempty"`
	ReasoningRequired *float64 `json:"reasoning_required,omitempty"`
	ToolComplexity    *float64 `json:"tool_complexity,omitempty"`
	ContextTokens     int      `json:"context_tokens"`
	CurrentTier       string   `json:"current_tier,omitempty"`
	LatencyMS         int64    `json:"latency_ms"`
	Cost              float64  `json:"cost"`
	// CostReported is false when the provider gave no cost, so Cost 0 means "unknown".
	CostReported bool `json:"cost_reported,omitempty"`
	// Classifier is the model that was asked ("decision-1" or "jev"), "" when none was.
	Classifier string `json:"classifier,omitempty"`
}

// EffortNone is recorded as a decision's effort when the routed tier takes no effort setting
// and the field was removed from the request.
const EffortNone = "none"

// Status is the latest state of one session.
type Status struct {
	Manual bool `json:"manual,omitempty"`
	Decision
	History []Decision `json:"history,omitempty"`
}

// One file per session, so concurrent sessions never clobber each other. Status files hold
// prompt text, so only the owner may read them. The directory also holds the settings file
// Claude Code is launched with, so it lives under the user's home rather than a temp
// directory that other users on the machine could create first.
var StatusDir = filepath.Join(stateDir(), "sessions")

const (
	dirMode      = 0o700
	fileMode     = 0o600
	historyLimit = 20
	staleAfter   = 7 * 24 * time.Hour
)

var (
	// statusMu serialises status updates: requests for one session arrive concurrently, and
	// each update reads the previous history before writing.
	statusMu  sync.Mutex
	pruned    bool
	unsafeIDs = regexp.MustCompile(`[^A-Za-z0-9_-]`)
)

func statusFile(session string) string {
	id := unsafeIDs.ReplaceAllString(session, "")
	if id == "" {
		return ""
	}
	return filepath.Join(StatusDir, id+".json")
}

// WriteDecision publishes a routed turn to the session's status file and the decision log.
// Recording is cosmetic and must never interfere with a request, so failures are swallowed.
func WriteDecision(session string, d Decision) {
	statusMu.Lock()
	defer statusMu.Unlock()
	status := Status{Decision: d}
	if previous := ReadStatus(session); previous != nil {
		status.History = previous.History
	}
	status.History = append(status.History, d)
	if len(status.History) > historyLimit {
		status.History = status.History[len(status.History)-historyLimit:]
	}
	writeStatus(session, status)
	appendLog(d)
}

// WriteManual records that the user picked a model themselves, so routing is paused.
func WriteManual(session string) {
	statusMu.Lock()
	defer statusMu.Unlock()
	writeStatus(session, Status{Manual: true, Decision: Decision{At: time.Now()}})
}

func writeStatus(session string, status Status) {
	file := statusFile(session)
	if file == "" {
		return
	}
	data, err := json.Marshal(status)
	if err != nil {
		return
	}
	if PrivateDir(StatusDir) != nil {
		return
	}
	// Written to a temp file and renamed, so the status line never reads a half-written file.
	tmp := file + ".tmp"
	if os.WriteFile(tmp, data, fileMode) != nil {
		return
	}
	os.Chmod(tmp, fileMode) // WriteFile's mode only applies on creation
	if os.Rename(tmp, file) != nil {
		os.Remove(tmp)
		return
	}
	if !pruned {
		pruned = true
		pruneStale(time.Now())
	}
}

// PrivateDir creates dir if it is missing and makes it owner-only. It refuses a directory
// that is a symlink or belongs to another user, since whoever controls it controls what
// d1 later reads back and what Claude Code loads as settings.
func PrivateDir(dir string) error {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to another user", dir)
	}
	return os.Chmod(dir, dirMode)
}

// ReadStatus returns the latest status for a session, or nil if there is none.
func ReadStatus(session string) *Status {
	file := statusFile(session)
	if file == "" {
		return nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var status Status
	if json.Unmarshal(data, &status) != nil {
		return nil
	}
	return &status
}

// LatestSession is the session whose status changed most recently, or "".
func LatestSession() string {
	entries, err := os.ReadDir(StatusDir)
	if err != nil {
		return ""
	}
	var latest string
	var newest time.Time
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if info.ModTime().After(newest) {
			newest, latest = info.ModTime(), strings.TrimSuffix(e.Name(), ".json")
		}
	}
	return latest
}

func pruneStale(now time.Time) {
	entries, err := os.ReadDir(StatusDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if now.Sub(info.ModTime()) > staleAfter {
			os.Remove(filepath.Join(StatusDir, e.Name()))
		}
	}
}

package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/decision"
	"github.com/8prct/decision1-router/internal/launch"
	"github.com/8prct/decision1-router/internal/rawjson"
	"github.com/8prct/decision1-router/internal/record"
	"github.com/8prct/decision1-router/internal/route"
)

// Env returns the environment Claude Code is launched with: pointed at the proxy, with
// "D1 Router" registered as an extra row in the /model picker and selected for this session.
// Capabilities are declared so Claude Code still composes thinking and effort for the tiers
// that support them; the proxy strips what a routed model cannot accept.
func Env(port int, existing []string) []string {
	set := map[string]string{
		"ANTHROPIC_BASE_URL":                                   fmt.Sprintf("http://127.0.0.1:%d", port),
		"CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY":           "1",
		"ANTHROPIC_CUSTOM_MODEL_OPTION":                        Sentinel,
		"ANTHROPIC_CUSTOM_MODEL_OPTION_NAME":                   "D1 Router",
		"ANTHROPIC_CUSTOM_MODEL_OPTION_DESCRIPTION":            "Route each turn to the cheapest model that can do it",
		"ANTHROPIC_CUSTOM_MODEL_OPTION_SUPPORTED_CAPABILITIES": "thinking,adaptive_thinking,interleaved_thinking,effort,max_effort",
		// Some Claude Code versions validate the model client-side before it reaches the
		// proxy; this defers to the API so the sentinel can pass through for rewriting.
		"CLAUDE_CODE_DISABLE_UNKNOWN_MODEL_WINDOW_ENFORCEMENT": "1",
	}
	userModel := false
	out := make([]string, 0, len(existing)+len(set)+1)
	for _, kv := range existing {
		name, value, _ := strings.Cut(kv, "=")
		if _, replaced := set[name]; replaced {
			continue
		}
		if name == "ANTHROPIC_MODEL" {
			if value == "" {
				continue
			}
			userModel = true
		}
		out = append(out, kv)
	}
	for name, value := range set {
		out = append(out, name+"="+value)
	}
	// ANTHROPIC_MODEL applies to this session only and is never written to settings. A
	// model the user set themselves still wins.
	if !userModel {
		out = append(out, "ANTHROPIC_MODEL="+Sentinel)
	}
	return out
}

// SettingsPath is Claude Code's user settings file.
func SettingsPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "settings.json")
}

func topLevelModel(path string) (model string, ok bool, raw []byte) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false, nil
	}
	var settings map[string]json.RawMessage
	if json.Unmarshal(raw, &settings) != nil {
		return "", false, raw
	}
	if json.Unmarshal(settings["model"], &model) != nil || model == "" {
		return "", false, raw
	}
	return model, true, raw
}

// ReadSavedModel returns the model saved as the user's default. A sentinel left behind by a
// session that did not exit cleanly is not a preference worth restoring.
func ReadSavedModel(path string) (model string, ok bool) {
	model, ok, _ = topLevelModel(path)
	if model == Sentinel {
		return "", false
	}
	return model, ok
}

var sentinelValue = regexp.MustCompile(`("model"\s*:\s*)"` + regexp.QuoteMeta(Sentinel) + `"`)

// RestoreSavedModel puts the previous model back if the settings file now holds the
// sentinel. Choosing a picker row with Enter makes Claude Code save it as the default for
// new sessions, and a saved "d1-router" would break plain `claude`, which has no proxy to
// resolve it. Anything other than an exact sentinel is left alone, so a real model chosen
// during the session survives. The rest of the file is preserved.
func RestoreSavedModel(path, previous string, had bool) bool {
	model, ok, raw := topLevelModel(path)
	if !ok || model != Sentinel {
		return false
	}
	var out []byte
	if had {
		replaced := false
		out = sentinelValue.ReplaceAllFunc(raw, func(match []byte) []byte {
			if replaced {
				return match
			}
			replaced = true
			return append(sentinelValue.FindSubmatch(match)[1], rawjson.Marshal(previous)...)
		})
	} else {
		var err error
		if out, err = withoutKey(raw, "model"); err != nil {
			return false
		}
	}
	return os.WriteFile(path, out, 0o644) == nil
}

// withoutKey re-emits a JSON object without one top-level key, keeping key order and the
// exact text of every value.
func withoutKey(raw []byte, drop string) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString("{")
	first := true
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := token.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		if key == drop {
			continue
		}
		if !first {
			out.WriteString(",")
		}
		first = false
		out.WriteString("\n  ")
		out.Write(rawjson.Marshal(key))
		out.WriteString(": ")
		if err := json.Indent(&out, value, "  ", "  "); err != nil {
			return nil, err
		}
	}
	if !first {
		out.WriteString("\n")
	}
	out.WriteString("}\n")
	return out.Bytes(), nil
}

// UserStatusLine returns the status-line command the user already configured, looking in
// each directory's settings.json in order, or "".
func UserStatusLine(dirs ...string) string {
	for _, dir := range dirs {
		raw, err := os.ReadFile(filepath.Join(dir, "settings.json"))
		if err != nil {
			continue
		}
		var settings struct {
			StatusLine struct {
				Command string `json:"command"`
			} `json:"statusLine"`
		}
		if json.Unmarshal(raw, &settings) == nil && settings.StatusLine.Command != "" {
			return settings.StatusLine.Command
		}
	}
	return ""
}

// StatusLineArgs writes a settings file that makes `d1 statusline` the session's status
// line and returns the flags that load it. Claude Code's UI shows the model it asked for,
// never the one the proxy routed to, so the status line is the only place the decision is
// visible. Passed as a file because inline JSON does not survive every shell.
func StatusLineArgs(dir, self string) []string {
	if os.Getenv("D1_NO_STATUSLINE") != "" {
		return nil
	}
	settings := map[string]any{"statusLine": map[string]string{
		"type": "command", "command": fmt.Sprintf("%q statusline", self),
	}}
	if record.PrivateDir(dir) != nil {
		return nil
	}
	file := filepath.Join(dir, "claude-settings.json")
	if os.WriteFile(file, rawjson.Marshal(settings), 0o600) != nil {
		return nil
	}
	return []string{"--settings", file}
}

// Run launches Claude Code behind the routing proxy and returns its exit code.
func Run(cfg *config.Config, args []string) int {
	path, err := exec.LookPath("claude")
	if err != nil {
		fmt.Fprintln(os.Stderr, "[d1] Claude Code is not installed, or `claude` is not on your PATH.\n"+
			"[d1] d1 runs the real Claude Code CLI; install it first: https://code.claude.com/docs/en/setup")
		return 1
	}
	key := config.LoadKeys().OpenRouter
	if key == "" {
		fmt.Fprintln(os.Stderr, "[d1] no OPENROUTER_API_KEY found - starting Claude Code without routing\n"+
			"[d1] put OPENROUTER_API_KEY=... in ~/.config/d1-router/env to enable routing")
		return launch.Spawn(path, args, os.Environ(), func() {})
	}

	record.LogPrompts = cfg.Log.LogPrompts
	settings := SettingsPath()
	// A sentinel left by a session that was killed would break plain `claude`; clear it now
	// rather than waiting for this session to end.
	RestoreSavedModel(settings, "", false)
	saved, had := ReadSavedModel(settings)

	// A gateway the user already routes Claude Code through stays the upstream.
	upstream := os.Getenv("ANTHROPIC_BASE_URL")
	if upstream == "" {
		upstream = DefaultUpstream
	}
	classifier := decision.New(cfg, legacyTarget(cfg, key))
	classifier.Warm()
	engine := &route.Engine{Cfg: cfg, Asker: classifier, Stderr: os.Stderr}
	port, closeProxy, err := StartProxy(cfg, engine, upstream)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[d1] could not start the routing proxy (%v) - starting Claude Code without routing\n", err)
		return launch.Spawn(path, args, os.Environ(), func() {})
	}

	env := Env(port, os.Environ())
	if self, err := os.Executable(); err == nil {
		if flags := StatusLineArgs(record.StatusDir, self); flags != nil {
			// Before the user's arguments: a flag placed after a subcommand such as
			// `mcp list` would be parsed as that subcommand's own option.
			args = append(flags, args...)
			home, _ := os.UserHomeDir()
			cwd, _ := os.Getwd()
			// The user's own status line keeps running: `d1 statusline` calls it and
			// appends its output.
			if chain := UserStatusLine(filepath.Join(cwd, ".claude"), filepath.Join(home, ".claude")); chain != "" {
				env = append(env, "D1_CHAIN_STATUSLINE="+chain)
			}
		}
	}
	if record.DebugEnabled() {
		fmt.Fprintf(os.Stderr, "[d1] routing decisions -> %s\n", record.DebugPath())
	}
	return launch.Spawn(path, args, env, func() {
		closeProxy()
		RestoreSavedModel(settings, saved, had)
	})
}

// legacyTarget is the Decision-1 target for an OpenRouter key.
func legacyTarget(cfg *config.Config, key string) config.Target {
	target, _ := cfg.Resolve("decision-1", config.Keys{OpenRouter: key})
	return target
}

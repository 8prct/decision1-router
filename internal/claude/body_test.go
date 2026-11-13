package claude

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/8prct/decision1-router/internal/config"
)

func mustParse(t *testing.T, raw string) Body {
	t.Helper()
	b, err := Parse([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return b
}

func TestParseRejectsNonObjects(t *testing.T) {
	for _, raw := range []string{"", "[]", "not json", `"str"`, "null"} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("Parse(%q) should fail", raw)
		}
	}
}

func TestModel(t *testing.T) {
	if got := mustParse(t, `{"model":"d1-router"}`).Model(); got != "d1-router" {
		t.Errorf("model = %q", got)
	}
	if got := mustParse(t, `{"model":42}`).Model(); got != "" {
		t.Errorf("non-string model = %q", got)
	}
}

func TestNewTurnPrompt(t *testing.T) {
	cases := map[string]struct{ body, want string }{
		"string content": {
			`{"tools":[{}],"messages":[{"role":"user","content":"fix the bug"}]}`, "fix the bug"},
		"text blocks joined": {
			`{"tools":[{}],"messages":[{"role":"user","content":[{"type":"text","text":"one"},{"type":"image"},{"type":"text","text":"two"}]}]}`,
			"one\ntwo"},
		"only the last message counts": {
			`{"tools":[{}],"messages":[{"role":"user","content":"old"},{"role":"assistant","content":"hi"},{"role":"user","content":"new"}]}`,
			"new"},
		"tool result continuation": {
			`{"tools":[{}],"messages":[{"role":"user","content":[{"type":"tool_result","content":"ok"},{"type":"text","text":"more"}]}]}`, ""},
		"no tools means an auxiliary call": {
			`{"messages":[{"role":"user","content":"title this"}]}`, ""},
		"empty tools": {
			`{"tools":[],"messages":[{"role":"user","content":"x"}]}`, ""},
		"last message from assistant": {
			`{"tools":[{}],"messages":[{"role":"user","content":"x"},{"role":"assistant","content":"y"}]}`, ""},
		"system reminder stripped": {
			`{"tools":[{}],"messages":[{"role":"user","content":"<system-reminder>\nnoise\n</system-reminder>\nreal ask <system-reminder>more</system-reminder>"}]}`,
			"real ask"},
		"only a reminder": {
			`{"tools":[{}],"messages":[{"role":"user","content":"<system-reminder>noise</system-reminder>"}]}`, ""},
		"no messages": {
			`{"tools":[{}],"messages":[]}`, ""},
	}
	for name, c := range cases {
		if got := NewTurnPrompt(mustParse(t, c.body)); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

func TestUnexpectedShapeIsNotFresh(t *testing.T) {
	for _, raw := range []string{
		`{"tools":[{}],"messages":{"role":"user"}}`,
		`{"tools":[{}],"messages":[{"role":"user","content":42}]}`,
		`{"tools":[{}],"messages":[42]}`,
		`{"tools":[{}],"messages":[{"role":"user","content":[42,"x",null]}]}`,
		`{"tools":"yes","messages":[{"role":"user","content":"x"}]}`,
		`{"tools":[{}]}`,
		`{}`,
	} {
		b := mustParse(t, raw)
		if got := NewTurnPrompt(b); got != "" {
			t.Errorf("NewTurnPrompt(%s) = %q, want empty", raw, got)
		}
		ConversationKey(b)
		SessionOf(b)
		ContextTokens(b)
		SanitizeTools(b)
		ApplyTier(b, config.Default().Tiers["fast"], "m")
	}
}

func TestSessionOf(t *testing.T) {
	cases := map[string]string{
		`{"metadata":{"user_id":"{\"session_id\":\"abc\",\"device\":\"d\"}"}}`: "abc",
		`{"metadata":{"user_id":"plain-id"}}`:                                  "",
		`{"metadata":{"user_id":"{\"session_id\":7}"}}`:                        "",
		`{"metadata":{}}`: "",
		`{}`:              "",
	}
	for raw, want := range cases {
		if got := SessionOf(mustParse(t, raw)); got != want {
			t.Errorf("SessionOf(%s) = %q, want %q", raw, got, want)
		}
	}
}

func TestConversationKey(t *testing.T) {
	base := `{"metadata":{"user_id":"{\"session_id\":\"abc\"}"},"messages":[{"role":"user","content":"first"},{"role":"assistant","content":"a"}]}`
	grown := `{"metadata":{"user_id":"{\"session_id\":\"abc\"}"},"messages":[{"role":"user","content":[{"type":"text","text":"first","cache_control":{"type":"ephemeral"}}]},{"role":"assistant","content":"a"},{"role":"user","content":"later"}]}`
	subagent := `{"metadata":{"user_id":"{\"session_id\":\"abc\"}"},"messages":[{"role":"user","content":"sub task"}]}`
	other := `{"metadata":{"user_id":"{\"session_id\":\"xyz\"}"},"messages":[{"role":"user","content":"first"}]}`

	key := ConversationKey(mustParse(t, base))
	if len(key) != 12 {
		t.Errorf("key = %q, want 12 hex chars", key)
	}
	if got := ConversationKey(mustParse(t, grown)); got != key {
		t.Error("key must be stable as the conversation grows and cache_control moves")
	}
	if ConversationKey(mustParse(t, subagent)) == key {
		t.Error("a sub-agent conversation must get its own key")
	}
	if ConversationKey(mustParse(t, other)) == key {
		t.Error("another session must get its own key")
	}
}

func TestContextTokensAndHasTools(t *testing.T) {
	b := mustParse(t, `{"tools":[{}],"messages":[{"role":"user","content":"12345678"}]}`)
	if got, want := ContextTokens(b), len(`[{"role":"user","content":"12345678"}]`)/4; got != want {
		t.Errorf("context tokens = %d, want %d", got, want)
	}
	if !HasTools(b) || HasTools(mustParse(t, `{"messages":[]}`)) {
		t.Error("HasTools wrong")
	}
	if !HasTools(mustParse(t, `{"tools":[]}`)) {
		t.Error("an empty tools array is still an agent request")
	}
}

func TestMessagesBytesUntouched(t *testing.T) {
	messages := `[ {"role":"user",  "content":"id 9007199254740993 and a < b && c > d, 日本語 é \/"} ]`
	raw := `{"model":"d1-router","max_tokens":1e3,"thinking":{"type":"adaptive"},"messages":` + messages +
		`,"output_config":{"effort":"high"},"tools":[{"name":"t","input_schema":{"type":"object"}}]}`
	b := mustParse(t, raw)
	SanitizeTools(b)
	ApplyTier(b, config.Default().Tiers["fast"], "claude-haiku-5-5")
	out := b.Encode()

	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}
	if !bytes.Equal(decoded["messages"], []byte(messages)) {
		t.Errorf("messages changed:\n got %s\nwant %s", decoded["messages"], messages)
	}
	if string(decoded["max_tokens"]) != "1e3" {
		t.Errorf("max_tokens re-encoded: %s", decoded["max_tokens"])
	}
	if string(decoded["tools"]) != `[{"name":"t","input_schema":{"type":"object"}}]` {
		t.Errorf("clean tools were re-encoded: %s", decoded["tools"])
	}
	if string(decoded["model"]) != `"claude-haiku-5-5"` {
		t.Errorf("model = %s", decoded["model"])
	}
}

func TestApplyTierStripsThinkingAndEffort(t *testing.T) {
	raw := `{"model":"d1-router","thinking":{"type":"adaptive"},
		"context_management":{"edits":[{"type":"clear_thinking_20251015"},{"type":"clear_tool_uses_20250919"}]},
		"output_config":{"effort":"high","format":{"type":"json"}}}`
	b := mustParse(t, raw)
	ApplyTier(b, config.Default().Tiers["fast"], "claude-haiku-5-5")
	if _, ok := b["thinking"]; ok {
		t.Error("thinking should be removed")
	}
	if got := string(b["context_management"]); strings.Contains(got, "clear_thinking") || !strings.Contains(got, "clear_tool_uses_20250919") {
		t.Errorf("context_management = %s", got)
	}
	if got := string(b["output_config"]); strings.Contains(got, "effort") || !strings.Contains(got, `"format"`) {
		t.Errorf("output_config = %s", got)
	}

	b = mustParse(t, `{"thinking":{"type":"adaptive"},"context_management":{"edits":[{"type":"clear_thinking_20251015"}]},"output_config":{"effort":"high"}}`)
	ApplyTier(b, config.Default().Tiers["fast"], "claude-haiku-5-5")
	for _, key := range []string{"thinking", "context_management", "output_config"} {
		if _, ok := b[key]; ok {
			t.Errorf("%s should be removed once empty, got %s", key, b[key])
		}
	}
}

func TestApplyTierKeepsThemWhenSupported(t *testing.T) {
	raw := `{"model":"d1-router","thinking":{"type":"adaptive"},"context_management":{"edits":[{"type":"clear_thinking_20251015"}]},"output_config":{"effort":"high"}}`
	b := mustParse(t, raw)
	ApplyTier(b, config.Default().Tiers["strong"], "claude-opus-5-5")
	if string(b["thinking"]) != `{"type":"adaptive"}` ||
		string(b["context_management"]) != `{"edits":[{"type":"clear_thinking_20251015"}]}` ||
		string(b["output_config"]) != `{"effort":"high"}` {
		t.Errorf("supported fields were altered: %s", b.Encode())
	}
	if b.Model() != "claude-opus-5-5" {
		t.Errorf("model = %q", b.Model())
	}
}

func TestSanitizeTools(t *testing.T) {
	raw := `{"tools":[
		{"name":"clean","input_schema":{"type":"object","properties":{"n":{"type":"number","minimum":1}}}},
		{"name":"dirty","input_schema":{"type":"object","properties":{
			"a":{"type":"number","exclusiveMinimum":true,"minimum":5},
			"b":{"type":"number","exclusiveMaximum":false,"maximum":9},
			"c":{"type":"number","exclusiveMinimum":true},
			"d":{"type":"array","items":[{"exclusiveMaximum":true,"maximum":12345678901234567890}]},
			"e":{"type":"number","exclusiveMinimum":3}}}}]}`
	b := mustParse(t, raw)
	SanitizeTools(b)
	var tools []struct {
		Name        string
		InputSchema struct {
			Properties map[string]json.RawMessage
		} `json:"input_schema"`
	}
	if err := json.Unmarshal(b["tools"], &tools); err != nil {
		t.Fatal(err)
	}
	props := tools[1].InputSchema.Properties
	want := map[string]string{
		"a": `{"exclusiveMinimum":5,"type":"number"}`,
		"b": `{"maximum":9,"type":"number"}`,
		"c": `{"type":"number"}`,
		"d": `{"items":[{"exclusiveMaximum":12345678901234567890}],"type":"array"}`,
		"e": `{"exclusiveMinimum":3,"type":"number"}`,
	}
	for key, w := range want {
		if got := string(props[key]); got != w {
			t.Errorf("%s = %s, want %s", key, got, w)
		}
	}
	if got := string(tools[0].InputSchema.Properties["n"]); got != `{"type":"number","minimum":1}` {
		t.Errorf("clean tool was re-encoded: %s", got)
	}
}

func TestApplyEffort(t *testing.T) {
	strong, fast := config.Default().Tiers["strong"], config.Default().Tiers["fast"]

	b := mustParse(t, `{"output_config": {"effort": "low", "format": {"type": "json"}}, "messages": [ {"role":"user","content":"a < b"} ]}`)
	if got := ApplyEffort(b, strong, "high"); got != "high" {
		t.Errorf("applied = %q", got)
	}
	if got := string(b["output_config"]); got != `{"effort":"high","format":{"type": "json"}}` {
		t.Errorf("output_config = %s", got)
	}
	if got := string(b["messages"]); got != `[ {"role":"user","content":"a < b"} ]` {
		t.Errorf("messages changed: %s", got)
	}

	b = mustParse(t, `{"model":"x"}`)
	if got := ApplyEffort(b, strong, "medium"); got != "medium" || string(b["output_config"]) != `{"effort":"medium"}` {
		t.Errorf("applied %q, output_config = %s; it should be created when the CLI sent none", got, b["output_config"])
	}

	for name, c := range map[string]struct {
		tier  config.Tier
		level string
	}{"tier without effort": {fast, "high"}, "no level": {strong, ""}} {
		raw := `{"output_config":{"effort":"low"}}`
		b = mustParse(t, raw)
		if got := ApplyEffort(b, c.tier, c.level); got != "" || string(b.Encode()) != raw {
			t.Errorf("%s: applied %q, body %s; want it untouched", name, got, b.Encode())
		}
	}

	b = mustParse(t, `{"output_config":"unexpected"}`)
	if got := ApplyEffort(b, strong, "high"); got != "" || string(b["output_config"]) != `"unexpected"` {
		t.Errorf("an output_config that is not an object must be left alone: applied %q, %s", got, b["output_config"])
	}
}

// Claude Code 2.1.322 appends a system-role message (hook context, tool additions) after the
// user's prompt, so the prompt is no longer the last message.
func TestNewTurnPromptSkipsTrailingSystemMessages(t *testing.T) {
	trailing := `{"role":"system","content":[{"type":"text","text":"SessionStart hook additional context"},{"type":"tool_addition"}]}`
	cases := map[string]struct{ body, want string }{
		"prompt followed by a system message": {
			`{"tools":[{}],"messages":[{"role":"user","content":[{"type":"text","text":"<system-reminder>x</system-reminder>"},{"type":"text","text":"fix the bug"}]},` + trailing + `]}`,
			"fix the bug"},
		"prompt followed by two system messages": {
			`{"tools":[{}],"messages":[{"role":"user","content":"fix the bug"},` + trailing + `,` + trailing + `]}`,
			"fix the bug"},
		"tool result followed by a system message is still a continuation": {
			`{"tools":[{}],"messages":[{"role":"user","content":"fix the bug"},{"role":"assistant","content":"ok"},{"role":"user","content":[{"type":"tool_result","content":"done"}]},` + trailing + `]}`,
			""},
		"assistant followed by a system message": {
			`{"tools":[{}],"messages":[{"role":"user","content":"x"},{"role":"assistant","content":"y"},` + trailing + `]}`,
			""},
		"only system messages": {
			`{"tools":[{}],"messages":[` + trailing + `]}`,
			""},
	}
	for name, c := range cases {
		if got := NewTurnPrompt(mustParse(t, c.body)); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

// Claude Code sends its own background requests with the session's model and tools. They
// are not something the user typed, so they must not be classified or change the pinned tier.
func TestNewTurnPromptIgnoresClaudeCodesOwnRequests(t *testing.T) {
	turn := func(text string) Body {
		raw, _ := json.Marshal(map[string]any{
			"tools":    []any{map[string]any{}},
			"messages": []any{map[string]any{"role": "user", "content": text}},
		})
		return mustParse(t, string(raw))
	}
	for _, text := range []string{
		"[SUGGESTION MODE: Suggest what the user might naturally type next into Claude Code.]\n\nFIRST: Look at the user's recent messages",
		"The user stepped away and is coming back. Recap in under 40 words, 1-2 plain sentences, no markdown.",
		"<system-reminder>x</system-reminder>\n[SUGGESTION MODE: Suggest what the user might naturally type next]",
		"<local-command-caveat>The command below was run directly in Claude Code, not sent to you as a request.</local-command-caveat>\n<command-name>/model</command-name>\n<command-message>model</command-message>\n<command-args></command-args>\n<local-command-stdout>Set model to D1 Router</local-command-stdout>",
	} {
		if got := NewTurnPrompt(turn(text)); got != "" {
			t.Errorf("classified one of Claude Code's own requests: %q", got)
		}
	}
	// A real prompt that follows a local command's record is still the user's.
	mixed := "<local-command-caveat>The command below was run directly.</local-command-caveat>\n<command-name>/effort</command-name>\n<local-command-stdout>Set effort level to medium</local-command-stdout>\nnow fix the login bug"
	if got := NewTurnPrompt(turn(mixed)); got != "now fix the login bug" {
		t.Errorf("got %q, want the user's own text", got)
	}
	// The same words typed by a person inside a longer prompt are not auxiliary.
	if got := NewTurnPrompt(turn("please explain what [SUGGESTION MODE: x] means in this log")); got == "" {
		t.Error("a prompt that merely mentions the marker must still be classified")
	}
}

// Package claude routes Claude Code's /v1/messages requests and launches the CLI behind the proxy.
package claude

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/rawjson"
)

// Sentinel is the model id offered as an extra row in Claude Code's /model picker. Claude
// Code sends it verbatim behind a custom base URL, so its presence in a request is an exact
// signal that the user wants the turn routed. Any other model is the user's own choice.
const Sentinel = "d1-router"

// Body is a request decoded one level deep. Values keep their original bytes, so anything
// the proxy does not deliberately change (above all `messages`) goes upstream untouched.
type Body = rawjson.Object

func Parse(raw []byte) (Body, error) { return rawjson.Parse(raw) }

// HasTools reports whether this is an agent request. Claude Code's own auxiliary calls
// (titles, summaries) carry no tools array.
func HasTools(b Body) bool {
	var tools []json.RawMessage
	return len(b["tools"]) > 0 && json.Unmarshal(b["tools"], &tools) == nil && tools != nil
}

type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type block struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func messages(b Body) []json.RawMessage {
	var msgs []json.RawMessage
	json.Unmarshal(b["messages"], &msgs)
	return msgs
}

// contentText returns the text of a message's content and whether it holds a tool result.
func contentText(content json.RawMessage, sep string) (text string, toolResult bool, ok bool) {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s, false, true
	}
	var blocks []json.RawMessage
	if json.Unmarshal(content, &blocks) != nil || blocks == nil {
		return "", false, false
	}
	var parts []string
	for _, raw := range blocks {
		var blk block
		if json.Unmarshal(raw, &blk) != nil {
			continue
		}
		switch blk.Type {
		case "tool_result":
			toolResult = true
		case "text":
			parts = append(parts, blk.Text)
		}
	}
	return strings.Join(parts, sep), toolResult, true
}

// Text Claude Code adds around what the user typed: reminders it injects, and the record of
// a local command (such as /model) that ran without being sent to the model. None of it is
// part of the request, and it measurably blunts a classifier.
var injectedBlocks = regexp.MustCompile(`(?s)<(system-reminder|local-command-caveat|local-command-stdout|local-command-stderr|command-name|command-message|command-args)>.*?</(system-reminder|local-command-caveat|local-command-stdout|local-command-stderr|command-name|command-message|command-args)>`)

// Openings of requests Claude Code makes on its own behalf with the session's model and
// tools: next-prompt suggestions and the recap shown when the user returns. Nobody typed
// them, so they must not be classified or move the tier pinned for the conversation.
var auxiliaryPrompts = []string{
	"[SUGGESTION MODE:",
	"The user stepped away and is coming back.",
}

func isAuxiliaryPrompt(prompt string) bool {
	for _, opening := range auxiliaryPrompts {
		if strings.HasPrefix(prompt, opening) {
			return true
		}
	}
	return false
}

// NewTurnPrompt returns the text of a genuinely new user turn, or "".
//
// A turn continues for many requests while Claude works through tool calls, and those
// continuations end in a tool_result rather than typed text. Routing them would re-ask the
// classifier on every tool call and let the model flip mid-task, so only the opening request
// of a turn counts. Claude Code may append system-role messages (hook context, tool
// additions) after the prompt, so the last message that is not one of those is the one
// examined. Text Claude Code injects around the prompt is removed, and its own background
// requests are ignored.
func NewTurnPrompt(b Body) string {
	var tools []json.RawMessage
	if json.Unmarshal(b["tools"], &tools) != nil || len(tools) == 0 {
		return ""
	}
	msgs := messages(b)
	var last message
	found := false
	for i := len(msgs) - 1; i >= 0 && !found; i-- {
		var m message
		if json.Unmarshal(msgs[i], &m) != nil {
			return ""
		}
		if m.Role != "system" {
			last, found = m, true
		}
	}
	if !found || last.Role != "user" {
		return ""
	}
	text, toolResult, ok := contentText(last.Content, "\n")
	if !ok || toolResult {
		return ""
	}
	prompt := strings.TrimSpace(injectedBlocks.ReplaceAllString(text, ""))
	if isAuxiliaryPrompt(prompt) {
		return ""
	}
	return prompt
}

// SessionOf returns the session id Claude Code embeds in request metadata, or "".
// metadata.user_id is itself a JSON string, not a plain id.
func SessionOf(b Body) string {
	var meta struct {
		UserID string `json:"user_id"`
	}
	if json.Unmarshal(b["metadata"], &meta) != nil {
		return ""
	}
	var user struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal([]byte(meta.UserID), &user) != nil {
		return ""
	}
	return user.SessionID
}

// ConversationKey identifies the conversation a request belongs to. Claude Code runs
// sub-agents through the same endpoint, so one pinned tier per session would let a
// sub-agent's choice leak into the main conversation. Only stable fields may be used: the
// session id plus the text of the first message, which is fixed once a conversation starts.
func ConversationKey(b Body) string {
	first := ""
	if msgs := messages(b); len(msgs) > 0 {
		var m message
		if json.Unmarshal(msgs[0], &m) == nil {
			first, _, _ = contentText(m.Content, "")
		}
	}
	sum := sha1.Sum([]byte(SessionOf(b) + "|" + first))
	return hex.EncodeToString(sum[:])[:12]
}

// ContextTokens is a rough size of the conversation so far.
func ContextTokens(b Body) int { return len(b["messages"]) / 4 }

// ApplyTier points a request at a model and removes fields that tier cannot accept. Claude
// Code composes the body for the model it thinks it is talking to, so routing down to a
// model without adaptive thinking while leaving `thinking` in place is a hard 400.
func ApplyTier(b Body, tier config.Tier, model string) {
	b["model"] = rawjson.Marshal(model)
	if !tier.Thinking {
		delete(b, "thinking")
		dropThinkingEdits(b)
	}
	if !tier.Effort {
		var oc map[string]json.RawMessage
		if json.Unmarshal(b["output_config"], &oc) == nil && oc != nil {
			if _, ok := oc["effort"]; ok {
				delete(oc, "effort")
				if len(oc) == 0 {
					delete(b, "output_config")
				} else {
					b["output_config"] = rawjson.Object(oc).Encode()
				}
			}
		}
	}
}

// ApplyEffort sets output_config.effort to the routed level and returns the level sent, or
// "" when nothing was set: there is no routed level, or the tier does not accept effort (in
// which case ApplyTier has already removed the field). output_config is created when the
// CLI sent none; its other keys are kept.
func ApplyEffort(b Body, tier config.Tier, level string) string {
	if level == "" || !tier.Effort {
		return ""
	}
	oc := rawjson.Object{}
	if raw, present := b["output_config"]; present {
		parsed, err := rawjson.Parse(raw)
		if err != nil {
			return ""
		}
		oc = parsed
	}
	oc["effort"] = rawjson.Marshal(level)
	b["output_config"] = oc.Encode()
	return level
}

// A context-management strategy that prunes thinking blocks is itself rejected once thinking
// is gone, so it has to go with it.
func dropThinkingEdits(b Body) {
	var cm map[string]json.RawMessage
	if json.Unmarshal(b["context_management"], &cm) != nil || cm == nil {
		return
	}
	var edits []json.RawMessage
	if json.Unmarshal(cm["edits"], &edits) != nil || edits == nil {
		return
	}
	kept := make([]json.RawMessage, 0, len(edits))
	for _, raw := range edits {
		var edit struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &edit) == nil && strings.Contains(strings.ToLower(edit.Type), "thinking") {
			continue
		}
		kept = append(kept, raw)
	}
	switch {
	case len(kept) == len(edits):
	case len(kept) == 0:
		delete(b, "context_management")
	default:
		cm["edits"] = rawjson.EncodeArray(kept)
		b["context_management"] = rawjson.Object(cm).Encode()
	}
}

// SanitizeTools fixes draft-04 relics in MCP tool schemas. Claude Code converts them before
// sending first-party but skips that when a custom base URL is set, so the API rejects the
// request: in draft 2020-12 exclusiveMinimum/exclusiveMaximum are numbers, not booleans.
// Only tools that actually change are re-encoded. It reports whether anything changed.
func SanitizeTools(b Body) bool {
	var tools []json.RawMessage
	if json.Unmarshal(b["tools"], &tools) != nil {
		return false
	}
	changed := false
	for i, raw := range tools {
		var tool map[string]json.RawMessage
		if json.Unmarshal(raw, &tool) != nil || tool == nil || len(tool["input_schema"]) == 0 {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(tool["input_schema"]))
		dec.UseNumber()
		var schema any
		if dec.Decode(&schema) != nil || !sanitizeSchema(schema) {
			continue
		}
		tool["input_schema"] = rawjson.Marshal(schema)
		tools[i] = rawjson.Object(tool).Encode()
		changed = true
	}
	if changed {
		b["tools"] = rawjson.EncodeArray(tools)
	}
	return changed
}

func sanitizeSchema(node any) (changed bool) {
	switch n := node.(type) {
	case []any:
		for _, v := range n {
			if sanitizeSchema(v) {
				changed = true
			}
		}
	case map[string]any:
		for _, pair := range [][2]string{{"exclusiveMinimum", "minimum"}, {"exclusiveMaximum", "maximum"}} {
			key, bound := pair[0], pair[1]
			flag, isBool := n[key].(bool)
			if !isBool {
				continue
			}
			if limit, isNumber := n[bound].(json.Number); flag && isNumber {
				n[key] = limit
				delete(n, bound)
			} else {
				delete(n, key)
			}
			changed = true
		}
		for _, v := range n {
			if sanitizeSchema(v) {
				changed = true
			}
		}
	}
	return changed
}

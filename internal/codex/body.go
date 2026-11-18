// Package codex routes Codex's Responses API requests and launches the CLI behind the proxy.
package codex

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/rawjson"
)

// Sentinel is the model id Codex sends when the user wants the turn routed.
const Sentinel = "d1-router"

type item struct {
	Type    string          `json:"type"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

func textOf(content json.RawMessage) string {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var parts []json.RawMessage
	if json.Unmarshal(content, &parts) != nil {
		return ""
	}
	var texts []string
	for _, raw := range parts {
		var part struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &part) == nil && (part.Type == "text" || part.Type == "input_text") {
			texts = append(texts, part.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// Blocks Codex injects into user messages; they are noise to a classifier.
var injected = []*regexp.Regexp{
	regexp.MustCompile(`(?is)<system[-_]reminder>.*?</system[-_]reminder>`),
	regexp.MustCompile(`(?is)<current_datetime>.*?</current_datetime>`),
	regexp.MustCompile(`(?is)<environment_context>.*?</environment_context>`),
}

func cleanPrompt(text string) string {
	for _, re := range injected {
		text = re.ReplaceAllString(text, "")
	}
	return strings.TrimSpace(text)
}

var auxiliaryPrompt = regexp.MustCompile(`(?i)^Generate a concise, single-line task title\b`)

// NewTurnPrompt returns the user text that starts a new Codex turn, or "" for tool
// continuations and Codex's own auxiliary requests.
func NewTurnPrompt(b rawjson.Object) string {
	raw := b.Array("input")
	items := make([]item, len(raw))
	agent := false
	for i, r := range raw {
		json.Unmarshal(r, &items[i]) // an item that does not decode stays empty and is skipped
		if items[i].Type == "additional_tools" {
			agent = true
		}
	}
	if !agent {
		return ""
	}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Type == "function_call_output" || it.Type == "custom_tool_call_output" {
			return ""
		}
		if it.Role != "user" {
			continue
		}
		if prompt := cleanPrompt(textOf(it.Content)); prompt != "" && !auxiliaryPrompt.MatchString(prompt) {
			return prompt
		}
	}
	return ""
}

// ConversationKey identifies the conversation a request belongs to, from the most stable
// field Codex provides.
func ConversationKey(b rawjson.Object) string {
	stable := b.String("prompt_cache_key")
	if stable == "" {
		var meta map[string]json.RawMessage
		if json.Unmarshal(b["client_metadata"], &meta) == nil {
			stable = rawjson.Object(meta).String("x-codex-turn-metadata")
		}
	}
	if stable == "" {
		first := ""
		for _, r := range b.Array("input") {
			var it item
			if json.Unmarshal(r, &it) == nil && it.Role == "user" {
				first = textOf(it.Content)
				break
			}
		}
		stable = b.String("instructions") + "|" + first
	}
	sum := sha1.Sum([]byte(stable))
	return hex.EncodeToString(sum[:])[:12]
}

// ContextTokens is a rough size of the conversation so far.
func ContextTokens(b rawjson.Object) int { return len(b["input"]) / 4 }

// Name hints for Codex models the config does not list. In OpenAI's current lineup Sol is
// the everyday coding model and Astra the most capable one, so Sol falls through to
// balanced.
var (
	longName   = regexp.MustCompile(`(?i)fable|long`)
	strongName = regexp.MustCompile(`(?i)astra|opus|strong|max|pro`)
	fastName   = regexp.MustCompile(`(?i)luna|haiku|fast|mini|nano`)
	gptName    = regexp.MustCompile(`(?i)^gpt-`)
)

// TierOfModel maps a Codex model id to a tier: a configured model first, then name
// heuristics for models the config does not list, or "" if it cannot tell.
func TierOfModel(cfg *config.Config, model string) string {
	if model == "" {
		return ""
	}
	for _, name := range config.TierNames {
		if cfg.Tiers[name].Codex == model {
			return name
		}
	}
	switch {
	case !gptName.MatchString(model):
		return ""
	case longName.MatchString(model):
		return "long"
	case strongName.MatchString(model):
		return "strong"
	case fastName.MatchString(model):
		return "fast"
	}
	return "balanced"
}

// UpstreamFor picks where a request goes: ChatGPT-login traffic (and the model catalog) to
// the ChatGPT backend, API-key traffic to the OpenAI API.
func UpstreamFor(h http.Header, path, chatgptURL, apiURL string) string {
	if strings.HasSuffix(path, "/models") || h.Get("chatgpt-account-id") != "" {
		return chatgptURL
	}
	return apiURL
}

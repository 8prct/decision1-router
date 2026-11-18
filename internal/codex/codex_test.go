package codex

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/rawjson"
	"github.com/8prct/decision1-router/internal/record"
)

func parse(t *testing.T, raw string) rawjson.Object {
	t.Helper()
	b, err := rawjson.Parse([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return b
}

const tools = `{"type":"additional_tools","tools":[]}`

func TestNewTurnPrompt(t *testing.T) {
	cases := map[string]struct{ body, want string }{
		"string content": {
			`{"input":[` + tools + `,{"role":"user","content":"fix the bug"}]}`, "fix the bug"},
		"input_text parts joined": {
			`{"input":[` + tools + `,{"role":"user","content":[{"type":"input_text","text":"one"},{"type":"input_image"},{"type":"text","text":"two"}]}]}`,
			"one\ntwo"},
		"latest user item wins": {
			`{"input":[` + tools + `,{"role":"user","content":"old"},{"role":"assistant","content":"hi"},{"role":"user","content":"new"}]}`, "new"},
		"context blocks removed": {
			`{"input":[` + tools + `,{"role":"user","content":"<environment_context>\ncwd\n</environment_context>\n<current_datetime>now</current_datetime>real ask<SYSTEM_REMINDER>x</SYSTEM_REMINDER><system-reminder>y</system-reminder>"}]}`,
			"real ask"},
		"skips a user item that is only context": {
			`{"input":[` + tools + `,{"role":"user","content":"the ask"},{"role":"user","content":"<environment_context>cwd</environment_context>"}]}`,
			"the ask"},
		"no additional_tools item": {
			`{"input":[{"role":"user","content":"fix the bug"}]}`, ""},
		"function output after the user item": {
			`{"input":[` + tools + `,{"role":"user","content":"x"},{"type":"function_call","name":"sh"},{"type":"function_call_output","output":"ok"}]}`, ""},
		"custom tool output after the user item": {
			`{"input":[` + tools + `,{"role":"user","content":"x"},{"type":"custom_tool_call_output","output":"ok"}]}`, ""},
		"title generation is auxiliary": {
			`{"input":[` + tools + `,{"role":"user","content":"Generate a concise, single-line task title for this"}]}`, ""},
		"input is a string": {`{"input":"fix the bug"}`, ""},
		"input missing":     {`{}`, ""},
		"odd items": {
			`{"input":[` + tools + `,42,null,"x",{"role":"user","content":7},{"role":"user","content":[1,null]}]}`, ""},
	}
	for name, c := range cases {
		if got := NewTurnPrompt(parse(t, c.body)); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

func TestConversationKey(t *testing.T) {
	a := ConversationKey(parse(t, `{"prompt_cache_key":"k1","input":[{"role":"user","content":"x"}]}`))
	b := ConversationKey(parse(t, `{"prompt_cache_key":"k1","input":[{"role":"user","content":"different"}]}`))
	c := ConversationKey(parse(t, `{"prompt_cache_key":"k2"}`))
	if len(a) != 12 || a != b || a == c {
		t.Errorf("prompt_cache_key should decide the key: %q %q %q", a, b, c)
	}
	m1 := ConversationKey(parse(t, `{"client_metadata":{"x-codex-turn-metadata":"m1"}}`))
	m2 := ConversationKey(parse(t, `{"client_metadata":{"x-codex-turn-metadata":"m2"}}`))
	if m1 == m2 {
		t.Error("turn metadata should distinguish conversations")
	}
	f1 := ConversationKey(parse(t, `{"instructions":"i","input":[{"role":"user","content":"first"},{"role":"user","content":"later"}]}`))
	f2 := ConversationKey(parse(t, `{"instructions":"i","input":[{"role":"user","content":"first"}]}`))
	f3 := ConversationKey(parse(t, `{"instructions":"i","input":[{"role":"user","content":"other"}]}`))
	if f1 != f2 || f1 == f3 {
		t.Error("fallback key should use instructions plus the first user text")
	}
	ConversationKey(parse(t, `{"input":"x","client_metadata":7}`))
}

func TestContextTokens(t *testing.T) {
	if got := ContextTokens(parse(t, `{"input":[12345678]}`)); got != len(`[12345678]`)/4 {
		t.Errorf("got %d", got)
	}
}

func TestTierOfModel(t *testing.T) {
	cfg := config.Default()
	cases := map[string]string{
		// The configured defaults.
		"gpt-6-luna": "fast", "gpt-6.2-sol": "balanced", "gpt-6.2-astra": "strong",
		// Models the config does not list are guessed from their name: Sol is the everyday
		// model and Astra the most capable one.
		"gpt-6.1-sol": "balanced", "gpt-6-astra": "strong", "gpt-6.1-terra": "balanced",
		"gpt-5.6-luna": "fast", "gpt-5.6-sol": "balanced",
		"gpt-7-mini": "fast", "gpt-7-pro": "strong", "gpt-7": "balanced", "d1-router": "", "": "",
	}
	for model, want := range cases {
		if got := TierOfModel(cfg, model); got != want {
			t.Errorf("TierOfModel(%q) = %q, want %q", model, got, want)
		}
	}
	cfg.Tiers["fast"] = config.Tier{Name: "fast", Codex: "custom-strong-sounding-pro"}
	if got := TierOfModel(cfg, "custom-strong-sounding-pro"); got != "fast" {
		t.Errorf("a configured model must win over name heuristics, got %q", got)
	}
}

const catalogJSON = `{"models":[
 {"slug":"gpt-6.2-astra","display_name":"Astra","visibility":"list","priority":1,
  "supported_reasoning_levels":[{"effort":"medium"},{"effort":"high"},{"effort":"xhigh"}],"default_reasoning_level":"medium","big":12345678901234567890},
 {"slug":"gpt-6.2-sol","display_name":"Sol","visibility":"list","priority":2,"upgrade":{"model":"gpt-6.2-astra"},
  "supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"}],"default_reasoning_level":"medium"},
 {"slug":"gpt-6-luna","display_name":"Luna","visibility":"hide",
  "supported_reasoning_levels":[{"effort":"low"}],"default_reasoning_level":"low"}
],"etag":"abc"}`

type catalogModel struct {
	Slug           string          `json:"slug"`
	DisplayName    string          `json:"display_name"`
	Description    string          `json:"description"`
	Visibility     string          `json:"visibility"`
	SupportedInAPI bool            `json:"supported_in_api"`
	Priority       int             `json:"priority"`
	Upgrade        json.RawMessage `json:"upgrade"`
	Levels         json.RawMessage `json:"supported_reasoning_levels"`
}

func decodeCatalog(t *testing.T, raw []byte) (models []catalogModel, etag string) {
	t.Helper()
	var c struct {
		Models []catalogModel `json:"models"`
		Etag   string         `json:"etag"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("catalog is not valid JSON: %v\n%s", err, raw)
	}
	return c.Models, c.Etag
}

func TestCatalogRewriteAddsSentinel(t *testing.T) {
	var c Catalog
	out := c.Rewrite(config.Default(), []byte(catalogJSON))
	models, etag := decodeCatalog(t, out)
	if len(models) != 4 || etag != "abc" {
		t.Fatalf("models = %d, etag = %q", len(models), etag)
	}
	first := models[0]
	if first.Slug != "d1-router" || first.DisplayName != "D1 Router" || first.Visibility != "list" ||
		!first.SupportedInAPI || first.Priority != 0 || string(first.Upgrade) != "null" || first.Description == "" {
		t.Errorf("sentinel entry = %+v", first)
	}
	if !strings.Contains(string(first.Levels), `"low"`) || strings.Contains(string(first.Levels), `"xhigh"`) {
		t.Errorf("sentinel should be cloned from the balanced model's entry: %s", first.Levels)
	}
	if models[1].Slug != "gpt-6.2-astra" || !strings.Contains(string(out), "12345678901234567890") {
		t.Errorf("existing entries must be preserved exactly: %s", out)
	}
}

func TestCatalogRewriteIsIdempotentAndTolerant(t *testing.T) {
	var c Catalog
	once := c.Rewrite(config.Default(), []byte(catalogJSON))
	twice := c.Rewrite(config.Default(), once)
	if !bytes.Equal(once, twice) {
		t.Error("rewriting a catalog that already has the sentinel must not change it")
	}
	for _, raw := range []string{`not json`, `{"models":"x"}`, `{"models":[]}`, `[]`, `{}`} {
		if got := c.Rewrite(config.Default(), []byte(raw)); string(got) != raw {
			t.Errorf("Rewrite(%s) = %s, want it unchanged", raw, got)
		}
	}
}

func TestCatalogRewriteFallsBackToAListedTemplate(t *testing.T) {
	var c Catalog
	out := c.Rewrite(config.Default(), []byte(`{"models":[{"slug":"a","visibility":"hide"},{"slug":"b","visibility":"list","tag":"b"}]}`))
	if !strings.Contains(string(out), `"slug":"d1-router"`) || strings.Count(string(out), `"tag":"b"`) != 2 {
		t.Errorf("sentinel should be cloned from the first listed model: %s", out)
	}
}

func TestClampEffort(t *testing.T) {
	var c Catalog
	c.Rewrite(config.Default(), []byte(catalogJSON))

	b := parse(t, `{"reasoning":{"effort":"xhigh","summary":"auto"}}`)
	c.ClampEffort(b, "gpt-6.2-sol")
	if got := string(b["reasoning"]); !strings.Contains(got, `"effort":"medium"`) || !strings.Contains(got, `"summary":"auto"`) {
		t.Errorf("unsupported effort should fall back to the model default: %s", got)
	}

	b = parse(t, `{"reasoning": {"effort": "high"}}`)
	c.ClampEffort(b, "gpt-6.2-astra")
	if got := string(b["reasoning"]); got != `{"effort": "high"}` {
		t.Errorf("a supported effort must be left untouched: %s", got)
	}

	for _, raw := range []string{`{"reasoning":{"effort":"xhigh"}}`, `{}`, `{"reasoning":7}`, `{"reasoning":{}}`} {
		b = parse(t, raw)
		c.ClampEffort(b, "unknown-model")
		if got := string(b.Encode()); got != raw {
			t.Errorf("unknown model changed %s to %s", raw, got)
		}
	}
}

func TestUpstreamFor(t *testing.T) {
	chat, api := "https://chatgpt.example/codex", "https://api.example/v1"
	account := http.Header{}
	account.Set("chatgpt-account-id", "acct")
	cases := []struct {
		h    http.Header
		path string
		want string
	}{
		{http.Header{}, "/models", chat},
		{http.Header{}, "/v1/models", chat},
		{account, "/responses", chat},
		{http.Header{}, "/responses", api},
		{http.Header{}, "/models/extra", api},
	}
	for _, c := range cases {
		if got := UpstreamFor(c.h, c.path, chat, api); got != c.want {
			t.Errorf("UpstreamFor(%v, %q) = %q, want %q", c.h, c.path, got, c.want)
		}
	}
}

func confidence(v float64) *float64 { return &v }

func TestDecisionEvents(t *testing.T) {
	events := string(DecisionEvents(record.Decision{Model: "gpt-6-luna", Reason: "classifier", Confidence: confidence(0.874)}))
	if !strings.Contains(events, "[d1] routed this turn to gpt-6-luna (classifier, confidence 0.87).") {
		t.Errorf("events = %s", events)
	}
	blocks := strings.Split(strings.TrimSuffix(events, "\n\n"), "\n\n")
	wantTypes := []string{"response.output_item.added", "response.output_text.delta", "response.output_item.done"}
	if len(blocks) != 3 || !strings.HasSuffix(events, "\n\n") {
		t.Fatalf("want 3 SSE events each ending in a blank line, got %d: %q", len(blocks), events)
	}
	var itemID string
	for i, blk := range blocks {
		eventLine, dataLine, ok := strings.Cut(blk, "\n")
		if !ok || eventLine != "event: "+wantTypes[i] || !strings.HasPrefix(dataLine, "data: ") {
			t.Fatalf("event %d malformed: %q", i, blk)
		}
		var data struct {
			Type   string `json:"type"`
			ItemID string `json:"item_id"`
			Item   struct {
				ID, Type, Role, Phase string
				Content               []struct{ Type, Text string }
			} `json:"item"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(dataLine, "data: ")), &data); err != nil {
			t.Fatalf("event %d data is not JSON: %v", i, err)
		}
		if data.Type != wantTypes[i] {
			t.Errorf("event %d type = %q", i, data.Type)
		}
		switch i {
		case 0:
			itemID = data.Item.ID
			if !strings.HasPrefix(itemID, "d1-") || data.Item.Role != "assistant" || data.Item.Phase != "commentary" ||
				data.Item.Type != "message" || len(data.Item.Content) != 0 {
				t.Errorf("added item = %+v", data.Item)
			}
		case 1:
			if data.ItemID != itemID {
				t.Errorf("delta item_id = %q, want %q", data.ItemID, itemID)
			}
		case 2:
			if data.Item.ID != itemID || len(data.Item.Content) != 1 || data.Item.Content[0].Type != "output_text" {
				t.Errorf("done item = %+v", data.Item)
			}
		}
	}

	noConfidence := string(DecisionEvents(record.Decision{Model: "gpt-6.2-astra", Reason: "override"}))
	if !strings.Contains(noConfidence, "[d1] routed this turn to gpt-6.2-astra (override).") {
		t.Errorf("events = %s", noConfidence)
	}
	unavailable := string(DecisionEvents(record.Decision{Model: "gpt-6.2-astra", Reason: "classifier-unavailable/no-change"}))
	if !strings.Contains(unavailable, "[d1] classifier unavailable; using gpt-6.2-astra.") {
		t.Errorf("events = %s", unavailable)
	}
}

func TestInjectAfterFirstEvent(t *testing.T) {
	stream := "event: response.created\ndata: {\"a\":1}\n\nevent: response.output_text.delta\ndata: {\"b\":2}\n\ndata: tail"
	want := "event: response.created\ndata: {\"a\":1}\n\nINJECTED\n\nevent: response.output_text.delta\ndata: {\"b\":2}\n\ndata: tail"
	readers := map[string]func(io.Reader) io.Reader{
		"whole":      func(r io.Reader) io.Reader { return r },
		"one byte":   iotest.OneByteReader,
		"half reads": iotest.HalfReader,
		"data + EOF": iotest.DataErrReader,
	}
	for name, wrap := range readers {
		body := io.NopCloser(wrap(strings.NewReader(stream)))
		got, err := io.ReadAll(InjectAfterFirstEvent(body, []byte("INJECTED\n\n")))
		if err != nil || string(got) != want {
			t.Errorf("%s: err %v\n got %q\nwant %q", name, err, got, want)
		}
	}
}

func TestInjectLeavesNonSSEAlone(t *testing.T) {
	for _, body := range []string{`{"error":"nope"}`, "", "plain\n\ntext", "event: only-one-incomplete\ndata: x"} {
		got, err := io.ReadAll(InjectAfterFirstEvent(io.NopCloser(strings.NewReader(body)), []byte("INJECTED\n\n")))
		if err != nil || string(got) != body {
			t.Errorf("body %q became %q (err %v)", body, got, err)
		}
	}
}

type closeSpy struct {
	io.Reader
	closed bool
}

func (c *closeSpy) Close() error { c.closed = true; return nil }

func TestInjectClosesUnderlyingBody(t *testing.T) {
	spy := &closeSpy{Reader: strings.NewReader("data: x\n\n")}
	InjectAfterFirstEvent(spy, nil).Close()
	if !spy.closed {
		t.Error("closing the wrapper must close the upstream body")
	}
}

func TestApplyEffort(t *testing.T) {
	var c Catalog
	c.Rewrite(config.Default(), []byte(catalogJSON))
	cases := []struct {
		name, body, model, level string
		want, wantReasoning      string
	}{
		{"supported level replaces the CLI's", `{"reasoning":{"effort":"medium","summary":"auto"}}`, "gpt-6.2-astra", "high",
			"high", `{"effort":"high","summary":"auto"}`},
		{"supported level is added when the CLI sent none", `{}`, "gpt-6.2-astra", "high",
			"high", `{"effort":"high"}`},
		{"unsupported level falls to the model default", `{"reasoning":{"effort":"low"}}`, "gpt-6-luna", "high",
			"low", `{"effort":"low"}`},
		{"unsupported level is not invented for a request without reasoning", `{}`, "gpt-6-luna", "high",
			"", ``},
		{"unknown model with reasoning", `{"reasoning":{"effort":"low"}}`, "mystery", "high",
			"high", `{"effort":"high"}`},
		{"unknown model without reasoning is left alone", `{}`, "mystery", "high",
			"", ``},
		{"no routed level clamps as before and reports none", `{"reasoning":{"effort":"xhigh"}}`, "gpt-6.2-sol", "",
			"", `{"effort":"medium"}`},
		{"no routed level leaves a supported effort alone", `{"reasoning": {"effort": "high"}}`, "gpt-6.2-astra", "",
			"", `{"effort": "high"}`},
	}
	for _, tc := range cases {
		b := parse(t, tc.body)
		if got := c.ApplyEffort(b, tc.model, tc.level); got != tc.want {
			t.Errorf("%s: applied %q, want %q", tc.name, got, tc.want)
		}
		if got := string(b["reasoning"]); got != tc.wantReasoning {
			t.Errorf("%s: reasoning = %s, want %s", tc.name, got, tc.wantReasoning)
		}
	}
}

func TestDecisionEventsNameTheEffort(t *testing.T) {
	events := string(DecisionEvents(record.Decision{Model: "gpt-6.2-astra", Effort: "high", Reason: "classifier", Confidence: confidence(0.9)}))
	if !strings.Contains(events, "[d1] routed this turn to gpt-6.2-astra, effort high (classifier, confidence 0.90).") {
		t.Errorf("events = %s", events)
	}
	events = string(DecisionEvents(record.Decision{Model: "gpt-6.2-astra", Effort: "low", Reason: "override"}))
	if !strings.Contains(events, "[d1] routed this turn to gpt-6.2-astra, effort low (override).") {
		t.Errorf("events = %s", events)
	}
}

func TestPickerEntryDoesNotNameOneClassifier(t *testing.T) {
	var c Catalog
	models, _ := decodeCatalog(t, c.Rewrite(config.Default(), []byte(catalogJSON)))
	if d := models[0].Description; d == "" || strings.Contains(d, "Decision-1") || strings.Contains(d, "Jev") {
		t.Errorf("description = %q; the classifier is the user's choice, so the picker row should not name one", d)
	}
}

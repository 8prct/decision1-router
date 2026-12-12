package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/decision"
	"github.com/8prct/decision1-router/internal/models"
	"github.com/8prct/decision1-router/internal/record"
	"github.com/8prct/decision1-router/internal/route"
)

type scriptedAsker struct {
	mu        sync.Mutex
	tier      string
	reasoning float64
	fail      bool
	calls     int
}

func (s *scriptedAsker) Ask(context.Context, decision.Input) (*decision.Answer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.fail {
		return nil, errors.New("classifier down")
	}
	return &decision.Answer{Tier: s.tier, Confidence: 0.9, HasConfidence: true, ReasoningRequired: s.reasoning}, nil
}

func (s *scriptedAsker) script(tier string, reasoning float64, fail bool) {
	s.mu.Lock()
	s.tier, s.reasoning, s.fail = tier, reasoning, fail
	s.mu.Unlock()
}

type seen struct {
	host, path, encoding, body string
}

type harness struct {
	base    string
	asker   *scriptedAsker
	mu      sync.Mutex
	seen    []seen
	status  int    // status the fake upstreams answer /responses with
	catalog string // the /models response; catalogJSON when empty
	models  *models.Catalog
}

func (h *harness) last() seen {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seen[len(h.seen)-1]
}

func (h *harness) lastModel(t *testing.T) string {
	t.Helper()
	var body struct{ Model string }
	if err := json.Unmarshal([]byte(h.last().body), &body); err != nil {
		t.Fatalf("upstream body is not JSON: %v", err)
	}
	return body.Model
}

const sseBody = "event: response.created\ndata: {\"type\":\"response.created\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\"}\n\n"

func newHarness(t *testing.T) *harness {
	t.Helper()
	oldDir, oldLog := record.StatusDir, record.LogPath
	root := t.TempDir()
	record.StatusDir = filepath.Join(root, "status")
	record.LogPath = filepath.Join(root, "decisions.jsonl")
	t.Cleanup(func() { record.StatusDir, record.LogPath = oldDir, oldLog })

	h := &harness{asker: &scriptedAsker{tier: "fast"}, status: 200}
	upstream := func(name string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			h.mu.Lock()
			h.seen = append(h.seen, seen{name, r.URL.Path, r.Header.Get("Accept-Encoding"), string(body)})
			status := h.status
			h.mu.Unlock()
			if strings.HasSuffix(r.URL.Path, "/models") {
				h.mu.Lock()
				catalog := h.catalog
				h.mu.Unlock()
				if catalog == "" {
					catalog = catalogJSON
				}
				io.WriteString(w, catalog)
				return
			}
			if status != 200 {
				w.WriteHeader(status)
				io.WriteString(w, `{"error":{"message":"nope"}}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, sseBody)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	chatgpt, api := upstream("chatgpt"), upstream("api")
	cfg := config.Default()
	h.models = &models.Catalog{}
	port, closeProxy, err := StartProxy(cfg, &route.Engine{Cfg: cfg, Asker: h.asker, Models: h.models}, "codex-test", chatgpt.URL+"/codex", api.URL+"/v1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeProxy)
	h.base = fmt.Sprintf("http://127.0.0.1:%d", port)
	return h
}

func (h *harness) do(t *testing.T, method, path, body string, headers ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, h.base+path, strings.NewReader(body))
	req.Header.Set("Accept-Encoding", "gzip")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := (&http.Transport{DisableCompression: true}).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

func turn(model, key, prompt string) string {
	return fmt.Sprintf(`{"model":%q,"prompt_cache_key":%q,"reasoning":{"effort":"xhigh"},"input":[%s,{"role":"user","content":%q}]}`,
		model, key, tools, prompt)
}

func followUp(model, key string) string {
	return fmt.Sprintf(`{"model":%q,"prompt_cache_key":%q,"input":[%s,{"role":"user","content":"x"},{"type":"function_call_output","output":"ok"}]}`,
		model, key, tools)
}

func TestFreshTurnIsRoutedAndAnnounced(t *testing.T) {
	h := newHarness(t)
	status, body := h.do(t, "POST", "/responses", turn("d1-router", "k1", "rename foo"), "chatgpt-account-id", "acct")
	if status != 200 {
		t.Fatalf("status = %d", status)
	}
	last := h.last()
	if h.lastModel(t) != "gpt-6-luna" || last.host != "chatgpt" || last.path != "/codex/responses" {
		t.Errorf("upstream saw %+v", last)
	}
	if last.encoding != "" {
		t.Errorf("a routed request must ask for an uncompressed stream, got Accept-Encoding %q", last.encoding)
	}
	created := strings.Index(body, "response.created")
	announce := strings.Index(body, "[d1] routed this turn to gpt-6-luna, effort low (classifier, confidence 0.90).")
	completed := strings.Index(body, "response.completed")
	if created < 0 || announce < created || completed < announce {
		t.Errorf("announcement should sit between the first and second events:\n%s", body)
	}
	st := record.ReadStatus("codex-test")
	if st == nil || st.Tier != "fast" || st.Model != "gpt-6-luna" || st.CLI != "codex" || st.Prompt != "rename foo" {
		t.Errorf("status = %+v", st)
	}
}

func TestEffortClampedToRoutedModel(t *testing.T) {
	h := newHarness(t)
	h.do(t, "GET", "/models", "")
	h.do(t, "POST", "/responses", turn("d1-router", "k1", "rename foo"))
	if !strings.Contains(h.last().body, `"effort":"low"`) {
		t.Errorf("xhigh is not supported by the fast model and should fall to its default: %s", h.last().body)
	}
}

func TestFollowUpReusesModelWithoutClassifying(t *testing.T) {
	h := newHarness(t)
	h.do(t, "POST", "/responses", turn("d1-router", "k1", "rename foo"))
	h.asker.mu.Lock()
	h.asker.tier = "strong"
	h.asker.mu.Unlock()
	_, body := h.do(t, "POST", "/responses", followUp("d1-router", "k1"))
	if h.lastModel(t) != "gpt-6-luna" {
		t.Errorf("follow-up model = %q", h.lastModel(t))
	}
	if h.asker.calls != 1 {
		t.Errorf("classifier calls = %d", h.asker.calls)
	}
	if strings.Contains(body, "[d1]") {
		t.Error("a follow-up must not announce a routing decision again")
	}
	h.do(t, "POST", "/responses", followUp("d1-router", "other-conversation"))
	if h.lastModel(t) != "gpt-6.3-astra" {
		t.Errorf("an unseen conversation should use the default tier, got %q", h.lastModel(t))
	}
}

func TestNonSentinelPassesThrough(t *testing.T) {
	h := newHarness(t)
	raw := turn("gpt-6.3-astra", "k1", "do it")
	_, body := h.do(t, "POST", "/responses", raw)
	last := h.last()
	if last.body != raw || last.host != "api" || last.path != "/v1/responses" {
		t.Errorf("upstream saw %+v", last)
	}
	if last.encoding != "gzip" {
		t.Errorf("an unrouted request keeps the client's Accept-Encoding, got %q", last.encoding)
	}
	if strings.Contains(body, "[d1]") || body != sseBody {
		t.Errorf("response changed: %q", body)
	}
	if st := record.ReadStatus("codex-test"); st == nil || !st.Manual {
		t.Errorf("status = %+v, want manual", st)
	}
	if h.asker.calls != 0 {
		t.Error("a user-selected model must not be classified")
	}
}

func TestModelsCatalogGainsSentinel(t *testing.T) {
	h := newHarness(t)
	status, body := h.do(t, "GET", "/models?client_version=1", "")
	if status != 200 {
		t.Fatalf("status = %d", status)
	}
	models, _ := decodeCatalog(t, []byte(body))
	if len(models) != 4 || models[0].Slug != "d1-router" {
		t.Errorf("catalog = %s", body)
	}
	if last := h.last(); last.host != "chatgpt" || last.path != "/codex/models" || last.encoding != "" {
		t.Errorf("upstream saw %+v; the catalog must be fetched uncompressed from the ChatGPT backend", last)
	}
}

func TestErrorResponseIsNotInjected(t *testing.T) {
	h := newHarness(t)
	h.status = 429
	status, body := h.do(t, "POST", "/responses", turn("d1-router", "k1", "rename foo"))
	if status != 429 || body != `{"error":{"message":"nope"}}` {
		t.Errorf("got %d %q", status, body)
	}
}

func TestUnparseableBodyPassesThrough(t *testing.T) {
	h := newHarness(t)
	h.do(t, "POST", "/responses", `{"model":"d1-router", broken`)
	if h.last().body != `{"model":"d1-router", broken` {
		t.Errorf("body = %s", h.last().body)
	}
}

func TestSentinelWithUnknownShapeUsesDefaultTier(t *testing.T) {
	h := newHarness(t)
	h.do(t, "POST", "/responses", `{"model":"d1-router","input":"just a string"}`)
	if h.lastModel(t) != "gpt-6.3-astra" || h.asker.calls != 0 {
		t.Errorf("model = %q, classifier calls = %d", h.lastModel(t), h.asker.calls)
	}
}

func TestArgs(t *testing.T) {
	base := "http://127.0.0.1:9"
	overrides := []string{
		"--config", `model_provider="d1"`,
		"--config", `model_providers.d1.name="D1 Router"`,
		"--config", `model_providers.d1.base_url="http://127.0.0.1:9"`,
		"--config", `model_providers.d1.wire_api="responses"`,
		"--config", `model_providers.d1.requires_openai_auth=true`,
		"--config", `model_providers.d1.supports_websockets=false`,
	}
	got := Args(base, []string{"exec", "do it"})
	want := slices.Concat([]string{"--model", "d1-router"}, overrides, []string{"exec", "do it"})
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	for _, user := range [][]string{{"--model", "gpt-6.3-astra"}, {"-m", "gpt-6.3-astra"}, {"--model=gpt-6.3-astra", "x"}} {
		got := Args(base, user)
		if !slices.Equal(got, slices.Concat(overrides, user)) {
			t.Errorf("a model the user passed must win: %q", got)
		}
	}
}

func lastEffort(t *testing.T, h *harness) string {
	t.Helper()
	var body struct {
		Reasoning struct {
			Effort string `json:"effort"`
		} `json:"reasoning"`
	}
	if err := json.Unmarshal([]byte(h.last().body), &body); err != nil {
		t.Fatalf("upstream body is not JSON: %v", err)
	}
	return body.Reasoning.Effort
}

func TestRoutedEffortReplacesTheCLISetting(t *testing.T) {
	h := newHarness(t)
	h.do(t, "GET", "/models", "")
	h.asker.script("strong", 0.9, false)
	_, body := h.do(t, "POST", "/responses", turn("d1-router", "k1", "find the deadlock"))
	if got := lastEffort(t, h); got != "high" {
		t.Errorf("upstream effort = %q, want the routed level (the CLI asked for xhigh)", got)
	}
	if !strings.Contains(body, "[d1] routed this turn to gpt-6.3-astra, effort high (classifier, confidence 0.90).") {
		t.Errorf("announcement should name the effort:\n%s", body)
	}
	if st := record.ReadStatus("codex-test"); st == nil || st.Effort != "high" {
		t.Errorf("status = %+v, want the applied effort recorded", st)
	}
}

func TestUnsupportedRoutedEffortFallsToModelDefault(t *testing.T) {
	h := newHarness(t)
	h.do(t, "GET", "/models", "")
	// The balanced model supports only low and medium; a routed "high" lands on its default.
	h.asker.script("balanced", 0.9, false)
	_, body := h.do(t, "POST", "/responses", turn("d1-router", "k1", "find the deadlock"))
	if got := lastEffort(t, h); got != "medium" {
		t.Errorf("upstream effort = %q, want the model's default", got)
	}
	if !strings.Contains(body, "effort medium") {
		t.Errorf("announcement should name the effort actually sent:\n%s", body)
	}
}

func TestEffortIsPinnedForTheTurn(t *testing.T) {
	h := newHarness(t)
	h.do(t, "GET", "/models", "")
	h.asker.script("strong", 0.9, false)
	h.do(t, "POST", "/responses", turn("d1-router", "k1", "find the deadlock"))
	h.asker.script("strong", 0.0, false)
	follow := strings.Replace(followUp("d1-router", "k1"), `"input":`, `"reasoning":{"effort":"medium"},"input":`, 1)
	h.do(t, "POST", "/responses", follow)
	if got := lastEffort(t, h); got != "high" {
		t.Errorf("follow-up effort = %q; it must match the turn's opening request", got)
	}
}

func TestClassifierFailureKeepsTheCLIEffort(t *testing.T) {
	h := newHarness(t)
	h.do(t, "GET", "/models", "")
	h.asker.script("", 0, true)
	_, body := h.do(t, "POST", "/responses", strings.Replace(turn("d1-router", "k1", "anything"), "xhigh", "medium", 1))
	if got := lastEffort(t, h); got != "medium" {
		t.Errorf("upstream effort = %q; with no classifier answer the CLI's setting stands", got)
	}
	if strings.Contains(body, "effort") {
		t.Errorf("no effort was chosen, so none should be announced:\n%s", body)
	}
	if st := record.ReadStatus("codex-test"); st == nil || st.Effort != "" {
		t.Errorf("status effort = %q, want none", st.Effort)
	}
}

// A new Codex session already carries tens of thousands of tokens of instructions and tool
// definitions, so the cache guard must not apply before anything has been cached.
func TestFirstTurnOfALargeSessionCanStillDowngrade(t *testing.T) {
	h := newHarness(t)
	big := strings.Repeat("x", 120000) // about 30000 tokens, over the 20000 guard
	first := fmt.Sprintf(`{"model":"d1-router","prompt_cache_key":"big","input":[%s,{"role":"developer","content":%q},{"role":"user","content":"rename foo"}]}`, tools, big)
	h.do(t, "POST", "/responses", first)
	if got := h.lastModel(t); got != "gpt-6-luna" {
		t.Errorf("first turn model = %q, want the fast tier", got)
	}
	h.asker.script("strong", 0.9, false)
	h.do(t, "POST", "/responses", strings.Replace(first, "rename foo", "now a hard one", 1))
	if got := h.lastModel(t); got != "gpt-6.3-astra" {
		t.Errorf("second turn model = %q, want an upgrade", got)
	}
	h.asker.script("fast", 0.0, false)
	h.do(t, "POST", "/responses", strings.Replace(first, "rename foo", "easy again", 1))
	if got := h.lastModel(t); got != "gpt-6.3-astra" {
		t.Errorf("third turn model = %q; once the conversation is cached on a model, the guard applies", got)
	}
}

func TestCodexFollowsTheNewestModelItsAccountLists(t *testing.T) {
	h := newHarness(t)
	h.catalog = `{"models":[
		{"slug":"gpt-6.4-astra","visibility":"list","supported_in_api":true},
		{"slug":"gpt-6.3-astra","visibility":"list","supported_in_api":true},
		{"slug":"gpt-6.2-sol","visibility":"list","supported_in_api":true},
		{"slug":"gpt-6.5-astra","visibility":"hide","supported_in_api":true},
		{"slug":"gpt-6-luna","visibility":"list","supported_in_api":true}]}`

	// Before Codex has fetched its model list, the configured model is used.
	h.asker.script("strong", 0.9, false)
	h.do(t, "POST", "/responses", turn("d1-router", "before", "find the deadlock"))
	if got := h.lastModel(t); got != "gpt-6.3-astra" {
		t.Errorf("before the list: model = %q", got)
	}

	h.do(t, "GET", "/models", "")
	_, body := h.do(t, "POST", "/responses", turn("d1-router", "after", "find the deadlock"))
	if got := h.lastModel(t); got != "gpt-6.4-astra" {
		t.Errorf("after the list: model = %q, want the newest listed Astra (a hidden one does not count)", got)
	}
	if !strings.Contains(body, "routed this turn to gpt-6.4-astra") {
		t.Errorf("the announcement should name the model actually used:\n%s", body)
	}
	h.asker.script("balanced", 0.9, false)
	h.do(t, "POST", "/responses", turn("d1-router", "everyday", "add a test"))
	if got := h.lastModel(t); got != "gpt-6.2-sol" {
		t.Errorf("balanced model = %q", got)
	}

	saved := &models.Catalog{}
	saved.Load(filepath.Join(filepath.Dir(record.LogPath), "models.json"))
	if got := saved.Newest("codex", "gpt-6.3-astra"); got != "gpt-6.4-astra" {
		t.Errorf("the list should be saved for the next launch: %q", got)
	}
}

package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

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

func (s *scriptedAsker) set(tier string) {
	s.mu.Lock()
	s.tier = tier
	s.mu.Unlock()
}

func (s *scriptedAsker) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

type harness struct {
	models        *models.Catalog
	modelList     string          // the /v1/models response; a 404 when empty
	modelRequests []*http.Request // GET /v1/models requests the fake upstream received
	base          string
	asker         *scriptedAsker
	mu            sync.Mutex
	seen          [][]byte // request bodies the fake upstream received
}

func (h *harness) last() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seen[len(h.seen)-1]
}

func (h *harness) lastModel(t *testing.T) string {
	t.Helper()
	var body struct{ Model string }
	if err := json.Unmarshal(h.last(), &body); err != nil {
		t.Fatalf("upstream body is not JSON: %v", err)
	}
	return body.Model
}

func (h *harness) post(t *testing.T, path, body string) {
	t.Helper()
	resp, err := http.Post(h.base+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func newHarness(t *testing.T) *harness { return newHarnessWith(t, func(*config.Config) {}) }

func newHarnessWith(t *testing.T, tune func(*config.Config)) *harness {
	t.Helper()
	oldDir, oldLog := record.StatusDir, record.LogPath
	root := t.TempDir()
	record.StatusDir = filepath.Join(root, "status")
	record.LogPath = filepath.Join(root, "decisions.jsonl")
	t.Cleanup(func() { record.StatusDir, record.LogPath = oldDir, oldLog })

	h := &harness{asker: &scriptedAsker{tier: "fast"}, models: &models.Catalog{}}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			h.mu.Lock()
			h.modelRequests = append(h.modelRequests, r.Clone(context.Background()))
			list := h.modelList
			h.mu.Unlock()
			if list == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			io.WriteString(w, list)
			return
		}
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.seen = append(h.seen, body)
		h.mu.Unlock()
		io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(upstream.Close)
	cfg := config.Default()
	tune(cfg)
	port, closeProxy, err := StartProxy(cfg, &route.Engine{Cfg: cfg, Asker: h.asker, Models: h.models}, upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeProxy)
	h.base = fmt.Sprintf("http://127.0.0.1:%d", port)
	return h
}

func freshTurn(session, first, prompt string) string {
	return fmt.Sprintf(`{"model":"d1-router","tools":[{"name":"t"}],"thinking":{"type":"adaptive"},`+
		`"metadata":{"user_id":"{\"session_id\":\"%s\"}"},`+
		`"messages":[{"role":"user","content":%q},{"role":"assistant","content":"ok"},{"role":"user","content":%q}]}`,
		session, first, prompt)
}

func toolFollowUp(session, first string) string {
	return fmt.Sprintf(`{"model":"d1-router","tools":[{"name":"t"}],`+
		`"metadata":{"user_id":"{\"session_id\":\"%s\"}"},`+
		`"messages":[{"role":"user","content":%q},{"role":"assistant","content":"ok"},`+
		`{"role":"user","content":[{"type":"tool_result","content":"done"}]}]}`, session, first)
}

func TestFreshTurnIsRouted(t *testing.T) {
	h := newHarness(t)
	h.post(t, "/v1/messages?beta=true", freshTurn("sess1", "hello", "rename foo"))
	if got := h.lastModel(t); got != "claude-haiku-5-5" {
		t.Errorf("upstream model = %q", got)
	}
	if strings.Contains(string(h.last()), `"thinking"`) {
		t.Error("thinking must be stripped for a tier that does not support it")
	}
	status := record.ReadStatus("sess1")
	if status == nil || status.Tier != "fast" || status.Model != "claude-haiku-5-5" ||
		status.Prompt != "rename foo" || status.CLI != "claude" || status.CurrentTier != "strong" {
		t.Errorf("status = %+v", status)
	}
}

func TestToolFollowUpReusesPinnedTier(t *testing.T) {
	h := newHarness(t)
	h.post(t, "/v1/messages", freshTurn("sess1", "hello", "rename foo"))
	h.asker.set("strong")
	h.post(t, "/v1/messages", toolFollowUp("sess1", "hello"))
	if got := h.lastModel(t); got != "claude-haiku-5-5" {
		t.Errorf("follow-up model = %q, want the tier pinned for the turn", got)
	}
	if h.asker.count() != 1 {
		t.Errorf("classifier called %d times; a tool follow-up must not be re-routed", h.asker.count())
	}
	h.post(t, "/v1/messages", freshTurn("sess1", "hello", "now a hard one"))
	if got := h.lastModel(t); got != "claude-opus-5-5" {
		t.Errorf("next turn model = %q", got)
	}
}

func TestNonSentinelPassesThroughUntouched(t *testing.T) {
	h := newHarness(t)
	agent := `{ "model":"claude-opus-5-5", "tools":[{"name":"t"}], "metadata":{"user_id":"{\"session_id\":\"sess1\"}"}, "messages":[{"role":"user","content":"x < y"}] }`
	h.post(t, "/v1/messages", agent)
	if string(h.last()) != agent {
		t.Errorf("body changed:\n got %s\nwant %s", h.last(), agent)
	}
	if status := record.ReadStatus("sess1"); status == nil || !status.Manual {
		t.Errorf("status = %+v, want manual", status)
	}
	if h.asker.count() != 0 {
		t.Error("a user-selected model must not be classified")
	}
}

func TestAuxiliaryCallDoesNotMarkManual(t *testing.T) {
	h := newHarness(t)
	h.post(t, "/v1/messages", freshTurn("sess1", "hello", "rename foo"))
	aux := `{"model":"claude-haiku-5-5","metadata":{"user_id":"{\"session_id\":\"sess1\"}"},"messages":[{"role":"user","content":"title this"}]}`
	h.post(t, "/v1/messages", aux)
	if string(h.last()) != aux {
		t.Errorf("auxiliary body changed: %s", h.last())
	}
	if status := record.ReadStatus("sess1"); status == nil || status.Manual {
		t.Errorf("status = %+v; a tool-less auxiliary call must not flip the session to manual", status)
	}
}

func TestUnparseableBodyPassesThrough(t *testing.T) {
	h := newHarness(t)
	h.post(t, "/v1/messages", `{"model":"d1-router", broken`)
	if string(h.last()) != `{"model":"d1-router", broken` {
		t.Errorf("body = %s", h.last())
	}
}

func TestOtherPathsPassThrough(t *testing.T) {
	h := newHarness(t)
	h.post(t, "/v1/messages/count_tokens", `{"model":"d1-router","tools":[{}],"messages":[{"role":"user","content":"x"}]}`)
	if got := h.lastModel(t); got != "claude-opus-5-5" {
		t.Errorf("count_tokens must have the sentinel rewritten to the pinned or default tier, got %q", got)
	}
	if h.asker.count() != 0 {
		t.Error("token counting must not trigger a second classification of the turn")
	}
	h.post(t, "/api/event_logging/batch", `{"model":"d1-router"}`)
	if string(h.last()) != `{"model":"d1-router"}` {
		t.Errorf("non-messages path was rewritten: %s", h.last())
	}
}

func TestSentinelWithoutFreshTurnUsesDefaultTier(t *testing.T) {
	h := newHarness(t)
	// A shape the fresh-turn rules do not recognise (no tools, e.g. after a format change).
	h.post(t, "/v1/messages", `{"model":"d1-router","messages":[{"role":"user","content":"hello"}]}`)
	if got := h.lastModel(t); got != "claude-opus-5-5" {
		t.Errorf("model = %q, want the default tier's model", got)
	}
	if h.asker.count() != 0 {
		t.Error("nothing to classify")
	}
}

func TestConversationsArePinnedSeparately(t *testing.T) {
	h := newHarness(t)
	h.post(t, "/v1/messages", freshTurn("sess1", "main", "easy"))
	h.asker.set("strong")
	h.post(t, "/v1/messages", freshTurn("sess1", "sub-agent task", "hard"))
	h.post(t, "/v1/messages", toolFollowUp("sess1", "main"))
	if got := h.lastModel(t); got != "claude-haiku-5-5" {
		t.Errorf("main conversation model = %q; a sub-agent's tier leaked into it", got)
	}
	h.post(t, "/v1/messages", toolFollowUp("sess1", "sub-agent task"))
	if got := h.lastModel(t); got != "claude-opus-5-5" {
		t.Errorf("sub-agent model = %q", got)
	}
}

func TestOldestConversationEvicted(t *testing.T) {
	h := newHarness(t)
	h.post(t, "/v1/messages", freshTurn("sess1", "conv-0", "easy"))
	for i := 1; i <= maxConversations; i++ {
		h.post(t, "/v1/messages", freshTurn("sess1", fmt.Sprintf("conv-%d", i), "easy"))
	}
	h.post(t, "/v1/messages", toolFollowUp("sess1", "conv-0"))
	if got := h.lastModel(t); got != "claude-opus-5-5" {
		t.Errorf("evicted conversation model = %q, want the default tier again", got)
	}
	h.post(t, "/v1/messages", toolFollowUp("sess1", fmt.Sprintf("conv-%d", maxConversations)))
	if got := h.lastModel(t); got != "claude-haiku-5-5" {
		t.Errorf("recent conversation model = %q", got)
	}
}

func TestStatusFallsBackToConversationKey(t *testing.T) {
	h := newHarness(t)
	body := `{"model":"d1-router","tools":[{"name":"t"}],"messages":[{"role":"user","content":"print mode prompt"}]}`
	h.post(t, "/v1/messages", body)
	parsed, _ := Parse([]byte(body))
	if status := record.ReadStatus(ConversationKey(parsed)); status == nil || status.Tier != "fast" {
		t.Errorf("status = %+v; a request without a session id should be filed under its conversation key", status)
	}
}

func TestDumpWritesPrivateFile(t *testing.T) {
	prefix := filepath.Join(t.TempDir(), "dump")
	t.Setenv("D1_DUMP", prefix)
	h := newHarness(t)
	h.post(t, "/v1/messages", freshTurn("sess1", "hello", "rename foo"))
	matches, _ := filepath.Glob(prefix + ".*.json")
	if len(matches) != 1 {
		t.Fatalf("dump files = %v", matches)
	}
	info, _ := os.Stat(matches[0])
	if info.Mode().Perm() != 0o600 {
		t.Errorf("dump mode = %o", info.Mode().Perm())
	}
	data, _ := os.ReadFile(matches[0])
	if !strings.Contains(string(data), `"d1-router"`) || !strings.Contains(string(data), "rename foo") {
		t.Errorf("dump should hold the request as received: %s", data)
	}
}

func lastEffort(t *testing.T, h *harness) string {
	t.Helper()
	var body struct {
		OutputConfig struct {
			Effort string `json:"effort"`
		} `json:"output_config"`
	}
	if err := json.Unmarshal(h.last(), &body); err != nil {
		t.Fatalf("upstream body is not JSON: %v", err)
	}
	return body.OutputConfig.Effort
}

// withEffort is a fresh turn in which the CLI itself asked for an effort level.
func withEffort(session, first, prompt, effort string) string {
	body := freshTurn(session, first, prompt)
	return strings.Replace(body, `"tools":`, `"output_config":{"effort":"`+effort+`","format":{"type":"text"}},"tools":`, 1)
}

func TestRoutedEffortReplacesTheCLISetting(t *testing.T) {
	h := newHarness(t)
	h.asker.script("strong", 0.9, false)
	h.post(t, "/v1/messages", withEffort("sess1", "hello", "find the deadlock", "low"))
	if got := lastEffort(t, h); got != "high" {
		t.Errorf("upstream effort = %q, want the routed level", got)
	}
	if !strings.Contains(string(h.last()), `"format":{"type":"text"}`) {
		t.Errorf("other output_config keys must survive: %s", h.last())
	}
	if st := record.ReadStatus("sess1"); st == nil || st.Effort != "high" || st.Model != "claude-opus-5-5" {
		t.Errorf("status = %+v, want the applied effort recorded", st)
	}
	logged, _ := record.ReadLog(time.Time{})
	if len(logged) != 1 || logged[0].Effort != "high" {
		t.Errorf("decision log = %+v", logged)
	}
}

func TestRoutedEffortIsAddedWhenTheCLISentNone(t *testing.T) {
	h := newHarness(t)
	h.asker.script("balanced", 0.1, false)
	h.post(t, "/v1/messages", freshTurn("sess1", "hello", "rename foo"))
	if got := lastEffort(t, h); got != "low" {
		t.Errorf("upstream effort = %q, want low", got)
	}
}

func TestEffortIsPinnedForTheTurn(t *testing.T) {
	h := newHarness(t)
	h.asker.script("strong", 0.9, false)
	h.post(t, "/v1/messages", freshTurn("sess1", "hello", "find the deadlock"))
	h.asker.script("strong", 0.0, false)
	h.post(t, "/v1/messages", toolFollowUp("sess1", "hello"))
	if got := lastEffort(t, h); got != "high" {
		t.Errorf("follow-up effort = %q; it must match the turn's opening request", got)
	}
	h.post(t, "/v1/messages/count_tokens", toolFollowUp("sess1", "hello"))
	if got := lastEffort(t, h); got != "high" {
		t.Errorf("count_tokens effort = %q", got)
	}
}

func TestFastTierSendsNoEffort(t *testing.T) {
	h := newHarness(t)
	h.asker.script("fast", 0.9, false)
	h.post(t, "/v1/messages", withEffort("sess1", "hello", "rename foo", "high"))
	if strings.Contains(string(h.last()), `"effort"`) {
		t.Errorf("a tier that does not accept effort must not be sent one: %s", h.last())
	}
	if st := record.ReadStatus("sess1"); st == nil || st.Effort != "none" {
		t.Errorf("status effort = %q, want \"none\": the tier takes no effort setting, which is different from leaving the CLI's alone", st.Effort)
	}
}

func TestClassifierFailureKeepsTheCLIEffort(t *testing.T) {
	h := newHarness(t)
	h.asker.script("", 0, true)
	h.post(t, "/v1/messages", withEffort("sess1", "hello", "anything", "medium"))
	if got := lastEffort(t, h); got != "medium" {
		t.Errorf("upstream effort = %q; with no classifier answer the CLI's setting stands", got)
	}
	if st := record.ReadStatus("sess1"); st == nil || st.Effort != "" {
		t.Errorf("status effort = %q, want none: the router did not choose one", st.Effort)
	}
	// A later turn that is classified must not inherit "no effort" from this one.
	h.asker.script("strong", 0.9, false)
	h.post(t, "/v1/messages", withEffort("sess1", "hello", "now a hard one", "medium"))
	if got := lastEffort(t, h); got != "high" {
		t.Errorf("next turn effort = %q", got)
	}
}

func TestEffortRoutingCanBeDisabled(t *testing.T) {
	h := newHarnessWith(t, func(cfg *config.Config) { cfg.Effort.Enabled = false })
	h.asker.script("strong", 0.9, false)
	h.post(t, "/v1/messages", withEffort("sess1", "hello", "find the deadlock", "low"))
	if got := lastEffort(t, h); got != "low" {
		t.Errorf("upstream effort = %q; with effort routing off the CLI's setting stands", got)
	}
}

func TestFirstTurnOfALargeConversationCanStillDowngrade(t *testing.T) {
	h := newHarness(t)
	big := strings.Repeat("x", 120000) // about 30000 tokens, over the 20000 guard
	h.post(t, "/v1/messages", freshTurn("sess1", big, "rename foo"))
	if got := h.lastModel(t); got != "claude-haiku-5-5" {
		t.Errorf("first turn model = %q, want the fast tier", got)
	}
	h.asker.script("strong", 0.9, false)
	h.post(t, "/v1/messages", freshTurn("sess1", big, "now a hard one"))
	h.asker.script("fast", 0.0, false)
	h.post(t, "/v1/messages", freshTurn("sess1", big, "easy again"))
	if got := h.lastModel(t); got != "claude-opus-5-5" {
		t.Errorf("third turn model = %q; once the conversation is cached on a model, the guard applies", got)
	}
}

func TestClaudeFetchesTheModelListOnceAndFollowsTheNewest(t *testing.T) {
	h := newHarness(t)
	h.mu.Lock()
	h.modelList = `{"data":[{"type":"model","id":"claude-opus-5-6"},{"type":"model","id":"claude-opus-5-5"},{"type":"model","id":"claude-haiku-5-5"}],"has_more":false}`
	h.mu.Unlock()

	h.asker.script("strong", 0.9, false)
	withAuth := func(body string) {
		t.Helper()
		req, _ := http.NewRequest("POST", h.base+"/v1/messages", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer user-token")
		req.Header.Set("Anthropic-Version", "2023-06-01")
		req.Header.Set("Anthropic-Beta", "oauth-2025-04-20")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	withAuth(freshTurn("sess1", "first", "find the deadlock"))

	// The list is fetched in the background; wait for it to land.
	deadline := time.Now().Add(3 * time.Second)
	for h.models.Newest("claude", "claude-opus-5-5") != "claude-opus-5-6" {
		if time.Now().After(deadline) {
			t.Fatal("the model list was never fetched")
		}
		time.Sleep(10 * time.Millisecond)
	}
	withAuth(freshTurn("sess1", "second", "find another deadlock"))
	if got := h.lastModel(t); got != "claude-opus-5-6" {
		t.Errorf("model = %q, want the newest listed Opus", got)
	}
	withAuth(freshTurn("sess1", "third", "and another"))

	h.mu.Lock()
	requests := h.modelRequests
	h.mu.Unlock()
	if len(requests) != 1 {
		t.Fatalf("model list fetched %d times, want once per session", len(requests))
	}
	got := requests[0]
	if got.Header.Get("Authorization") != "Bearer user-token" || got.Header.Get("Anthropic-Version") != "2023-06-01" ||
		got.Header.Get("Anthropic-Beta") != "oauth-2025-04-20" {
		t.Errorf("the list must be fetched with the CLI's own credentials: %v", got.Header)
	}
	if got.Header.Get("Content-Length") != "" || got.Header.Get("Content-Type") != "" {
		t.Errorf("request headers that do not apply to a GET were copied: %v", got.Header)
	}

	saved := &models.Catalog{}
	saved.Load(filepath.Join(filepath.Dir(record.LogPath), "models.json"))
	if got := saved.Newest("claude", "claude-opus-5-5"); got != "claude-opus-5-6" {
		t.Errorf("the list should be saved for the next launch: %q", got)
	}
}

func TestClaudeModelListFailureKeepsTheConfiguredModels(t *testing.T) {
	h := newHarness(t) // the fake upstream answers /v1/models with 404
	h.asker.script("strong", 0.9, false)
	h.post(t, "/v1/messages", freshTurn("sess1", "first", "find the deadlock"))
	time.Sleep(100 * time.Millisecond)
	h.post(t, "/v1/messages", freshTurn("sess1", "second", "and another"))
	if got := h.lastModel(t); got != "claude-opus-5-5" {
		t.Errorf("model = %q, want the configured model when no list is available", got)
	}
}

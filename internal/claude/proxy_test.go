package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/decision"
	"github.com/8prct/decision1-router/internal/record"
	"github.com/8prct/decision1-router/internal/route"
)

type scriptedAsker struct {
	mu    sync.Mutex
	tier  string
	calls int
}

func (s *scriptedAsker) Ask(context.Context, decision.Input) (*decision.Answer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return &decision.Answer{Tier: s.tier, Confidence: 0.9, HasConfidence: true}, nil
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
	base  string
	asker *scriptedAsker
	mu    sync.Mutex
	seen  [][]byte // request bodies the fake upstream received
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

func newHarness(t *testing.T) *harness {
	t.Helper()
	oldDir, oldLog := record.StatusDir, record.LogPath
	root := t.TempDir()
	record.StatusDir = filepath.Join(root, "status")
	record.LogPath = filepath.Join(root, "decisions.jsonl")
	t.Cleanup(func() { record.StatusDir, record.LogPath = oldDir, oldLog })

	h := &harness{asker: &scriptedAsker{tier: "fast"}}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.seen = append(h.seen, body)
		h.mu.Unlock()
		io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(upstream.Close)
	cfg := config.Default()
	port, closeProxy, err := StartProxy(cfg, &route.Engine{Cfg: cfg, Asker: h.asker}, upstream.URL)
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

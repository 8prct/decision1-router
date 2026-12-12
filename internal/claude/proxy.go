package claude

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/models"
	"github.com/8prct/decision1-router/internal/proxy"
	"github.com/8prct/decision1-router/internal/record"
	"github.com/8prct/decision1-router/internal/route"
)

// DefaultUpstream is where Claude Code's requests go once routed.
const DefaultUpstream = "https://api.anthropic.com"

// maxConversations bounds the pinned-tier table; the oldest conversation is evicted.
const maxConversations = 50

type pinned struct{ tier, model, effort string }

// conversations remembers the tier routed for each conversation's turn in flight. Follow-up
// requests reuse it, and the cache-rebuild guard needs it to know what the prompt cache was
// built on.
type conversations struct {
	mu    sync.Mutex
	byKey map[string]pinned
	order []string
}

func (c *conversations) get(key string) (pinned, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.byKey[key]
	return p, ok
}

func (c *conversations) set(key string, p pinned) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.byKey[key]; !exists {
		if len(c.order) >= maxConversations {
			delete(c.byKey, c.order[0])
			c.order = c.order[1:]
		}
		c.order = append(c.order, key)
	}
	c.byKey[key] = p
}

// StartProxy starts the loopback proxy Claude Code is pointed at.
func StartProxy(cfg *config.Config, eng *route.Engine, upstream string) (port int, closeFn func(), err error) {
	convos := &conversations{byKey: map[string]pinned{}}
	list := &modelList{eng: eng, upstream: upstream}
	hooks := proxy.Hooks{
		Rewrite: func(r *http.Request, body []byte) ([]byte, string) {
			if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/v1/messages") {
				record.Debugf("claude request %s %s", r.Method, r.URL.Path)
				return body, upstream
			}
			// With D1_DEBUG the response is read back to confirm which model served it, so
			// it has to arrive uncompressed. Not worth the bandwidth in normal operation.
			if record.DebugEnabled() {
				r.Header.Del("Accept-Encoding")
			}
			return rewrite(cfg, eng, convos, list, r, body), upstream
		},
	}
	if record.DebugEnabled() {
		hooks.Response = reportServedModel
	}
	return proxy.Start(hooks)
}

func rewrite(cfg *config.Config, eng *route.Engine, convos *conversations, list *modelList, r *http.Request, raw []byte) []byte {
	b, err := Parse(raw)
	if err != nil {
		record.Debugf("claude passthrough, could not parse body: %v", err)
		return raw
	}
	// Claude Code's request shape is undocumented and moves; D1_DUMP captures it.
	dump(raw)
	sanitized := SanitizeTools(b)

	// Anything that is not the sentinel is a model the user chose, and an explicit choice
	// beats the router. That also covers Claude Code's own cheap calls for titles and
	// summaries, which must never be pinned up to the session's tier.
	if b.Model() != Sentinel {
		record.Debugf("claude passthrough, user selected %s", b.Model())
		// Only a real agent turn reflects the user's choice; auxiliary calls carry no tools
		// and must not flip the status line to manual mid-session.
		if HasTools(b) && r.URL.Path == "/v1/messages" {
			record.WriteManual(SessionOf(b))
		}
		if sanitized {
			return b.Encode()
		}
		return raw
	}

	list.fetchOnce(r.Header)
	key := ConversationKey(b)
	state, known := convos.get(key)
	if !known {
		state = pinned{tier: cfg.Policy.DefaultTier, model: eng.ModelFor("claude", cfg.Policy.DefaultTier)}
	}
	// Token counting for the same turn must not be classified a second time.
	var routed *route.Outcome
	if prompt := NewTurnPrompt(b); prompt != "" && r.URL.Path == "/v1/messages" {
		// `claude -p` omits metadata on the first request, so the conversation key stands in
		// as the id the decision is filed under.
		session := SessionOf(b)
		if session == "" {
			session = key
		}
		routeTurn := eng.Route
		if !known {
			routeTurn = eng.RouteFirstTurn
		}
		out := routeTurn(r.Context(), "claude", session, prompt, state.tier, ContextTokens(b))
		// An empty effort means the router chose none for this turn (no classifier answer),
		// so the CLI's own setting stands for the whole turn.
		state = pinned{tier: out.Tier, model: out.Model, effort: out.Effort}
		routed = &out
	}
	// The sentinel is not a real model, so every routed request is rewritten, including
	// follow-ups that reuse the tier and effort chosen for the turn.
	ApplyTier(b, cfg.Tiers[state.tier], state.model)
	state.effort = ApplyEffort(b, cfg.Tiers[state.tier], state.effort)
	if routed != nil {
		// Recorded after applying, so the status line and log show the effort actually sent.
		routed.Effort = state.effort
		// A tier that takes no effort setting had it removed, which is not the same as
		// leaving the CLI's setting alone; the record says so.
		if !cfg.Tiers[state.tier].Effort {
			routed.Effort = record.EffortNone
		}
		convos.set(key, state)
		record.WriteDecision(routed.Session, routed.Decision)
		record.Debugf("claude %s %s -> %s effort=%s (%s) %dms ctx~%d", key, routed.CurrentTier, routed.Tier,
			orUnchanged(routed.Effort), routed.Reason, routed.LatencyMS, routed.ContextTokens)
	}
	return b.Encode()
}

func orUnchanged(effort string) string {
	if effort == "" {
		return "unchanged"
	}
	return effort
}

func dump(raw []byte) {
	prefix := os.Getenv("D1_DUMP")
	if prefix == "" {
		return
	}
	os.WriteFile(fmt.Sprintf("%s.%d.json", prefix, time.Now().UnixNano()/int64(time.Millisecond)), raw, 0o600)
}

var servedModel = regexp.MustCompile(`"model"\s*:\s*"([^"]+)"`)

// reportServedModel logs the model the API itself says it used, so routing can be confirmed
// from the wire rather than trusted from our own decision log. Claude Code's UI always shows
// the model it asked for, never the one the proxy rewrote to.
func reportServedModel(r *http.Request, resp *http.Response) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		return
	}
	resp.Body = &modelSniffer{ReadCloser: resp.Body, status: resp.StatusCode}
}

type modelSniffer struct {
	io.ReadCloser
	status int
	seen   []byte
	done   bool
}

func (m *modelSniffer) Read(p []byte) (int, error) {
	n, err := m.ReadCloser.Read(p)
	if !m.done && n > 0 {
		m.seen = append(m.seen, p[:n]...)
		if match := servedModel.FindSubmatch(m.seen); match != nil {
			record.Debugf("claude %d served by %s", m.status, match[1])
			m.done, m.seen = true, nil
		} else if len(m.seen) > 64<<10 {
			m.done, m.seen = true, nil
		}
	}
	return n, err
}

// modelList fetches Anthropic's model list once per session, so tiers can follow their
// family to the newest model. Claude Code does not always request the list itself (it does
// not in print mode), so the proxy asks, with the credentials Claude Code is already
// sending. It runs in the background: the turn that starts it is never delayed, and until
// it lands the list saved by an earlier session, or the configured model, is used.
type modelList struct {
	eng      *route.Engine
	upstream string
	once     sync.Once
}

func (m *modelList) fetchOnce(headers http.Header) {
	if m.eng.Models == nil || !m.eng.Cfg.Models.FollowLatest {
		return
	}
	m.once.Do(func() {
		headers = headers.Clone()
		for _, name := range []string{"Content-Length", "Content-Type", "Accept-Encoding", "Host"} {
			headers.Del(name)
		}
		go m.fetch(headers)
	})
}

func (m *modelList) fetch(headers http.Header) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(m.upstream, "/")+"/v1/models?limit=1000", nil)
	if err != nil {
		return
	}
	req.Header = headers
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		record.Debugf("claude model list: %v", err)
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil || resp.StatusCode != http.StatusOK {
		record.Debugf("claude model list: HTTP %d", resp.StatusCode)
		return
	}
	ids := models.ClaudeListedIDs(body)
	record.Debugf("claude model list: %d models", len(ids))
	for _, line := range m.eng.SetModels("claude", ids) {
		record.Debugf("%s", line)
	}
}

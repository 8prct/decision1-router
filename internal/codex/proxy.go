package codex

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/models"
	"github.com/8prct/decision1-router/internal/proxy"
	"github.com/8prct/decision1-router/internal/rawjson"
	"github.com/8prct/decision1-router/internal/record"
	"github.com/8prct/decision1-router/internal/route"
)

const (
	// ChatGPTUpstream serves ChatGPT-login traffic and the model catalog.
	ChatGPTUpstream = "https://chatgpt.com/backend-api/codex"
	// APIUpstream serves API-key traffic.
	APIUpstream = "https://api.openai.com/v1"

	maxConversations = 50
	maxCatalogBytes  = 8 << 20
)

type pinned struct{ tier, model, effort string }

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

// StartProxy starts the loopback proxy Codex is pointed at. statusID is the id routing
// decisions are filed under, since Codex requests carry no session id of their own.
func StartProxy(cfg *config.Config, eng *route.Engine, statusID, chatgptURL, apiURL string) (port int, closeFn func(), err error) {
	convos := &conversations{byKey: map[string]pinned{}}
	catalog := &Catalog{}

	isModels := func(r *http.Request) bool {
		return r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models")
	}
	return proxy.Start(proxy.Hooks{
		Rewrite: func(r *http.Request, body []byte) ([]byte, string) {
			upstream := UpstreamFor(r.Header, r.URL.Path, chatgptURL, apiURL)
			switch {
			case isModels(r):
				// The catalog is rewritten on the way back, so it must arrive uncompressed.
				r.Header.Del("Accept-Encoding")
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/responses"):
				body = rewrite(cfg, eng, convos, catalog, statusID, r, body)
			}
			return body, upstream
		},
		Response: func(r *http.Request, resp *http.Response) {
			ok := resp.StatusCode >= 200 && resp.StatusCode < 300 && resp.Header.Get("Content-Encoding") == ""
			switch {
			case isModels(r) && ok:
				raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogBytes))
				resp.Body.Close()
				if err == nil {
					for _, line := range eng.SetModels("codex", models.CodexListedIDs(raw)) {
						record.Debugf("%s", line)
					}
					raw = catalog.Rewrite(cfg, raw)
				}
				resp.Body = io.NopCloser(bytes.NewReader(raw))
				resp.Header.Del("Content-Length")
			case ok:
				if d, routed := proxy.State(r).(record.Decision); routed {
					resp.Body = InjectAfterFirstEvent(resp.Body, DecisionEvents(d))
					resp.Header.Del("Content-Length")
				}
			}
		},
	})
}

func rewrite(cfg *config.Config, eng *route.Engine, convos *conversations, catalog *Catalog, statusID string, r *http.Request, raw []byte) []byte {
	b, err := rawjson.Parse(raw)
	if err != nil {
		record.Debugf("codex passthrough, could not parse body: %v", err)
		return raw
	}
	// Codex's request shape is not a public contract; D1_DUMP captures it.
	if prefix := os.Getenv("D1_DUMP"); prefix != "" {
		os.WriteFile(fmt.Sprintf("%s.%d.json", prefix, time.Now().UnixNano()/int64(time.Millisecond)), raw, 0o600)
	}
	prompt := NewTurnPrompt(b)

	// Any model other than the sentinel is one the user picked; it passes through as sent.
	if b.Model() != Sentinel {
		if prompt != "" {
			record.WriteManual(statusID)
		}
		return raw
	}

	key := ConversationKey(b)
	state, known := convos.get(key)
	if !known {
		state = pinned{tier: cfg.Policy.DefaultTier, model: eng.ModelFor("codex", cfg.Policy.DefaultTier)}
	}
	var routed *route.Outcome
	if prompt != "" {
		routeTurn := eng.Route
		if !known {
			routeTurn = eng.RouteFirstTurn
		}
		out := routeTurn(r.Context(), "codex", statusID, prompt, state.tier, ContextTokens(b))
		// An empty effort means the router chose none for this turn (no classifier answer),
		// so the CLI's own setting stands for the whole turn.
		state = pinned{tier: out.Tier, model: out.Model, effort: out.Effort}
		routed = &out
	}
	b["model"] = rawjson.Marshal(state.model)
	state.effort = catalog.ApplyEffort(b, state.model, state.effort)
	if routed != nil {
		// Recorded after applying, so the announcement and log show the effort actually sent.
		routed.Effort = state.effort
		convos.set(key, state)
		record.WriteDecision(statusID, routed.Decision)
		effort := routed.Effort
		if effort == "" {
			effort = "unchanged"
		}
		record.Debugf("codex %s %s -> %s effort=%s (%s) %dms", key, routed.CurrentTier, routed.Tier, effort, routed.Reason, routed.LatencyMS)
		// The decision is announced in the response stream, which therefore has to arrive
		// uncompressed.
		proxy.SetState(r, routed.Decision)
		r.Header.Del("Accept-Encoding")
	}
	return b.Encode()
}

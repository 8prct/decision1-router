package codex

import (
	"encoding/json"
	"slices"
	"sync"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/rawjson"
)

type modelInfo struct {
	efforts       []string
	defaultEffort string
}

// Catalog remembers what Codex's model catalog says each model supports, so a routed
// request can be adjusted to the model it ends up on.
type Catalog struct {
	mu     sync.Mutex
	models map[string]modelInfo
}

// Rewrite adds the "D1 Router" entry to Codex's model catalog so it shows in the picker,
// and caches every entry. Anything it does not understand is returned unchanged.
func (c *Catalog) Rewrite(cfg *config.Config, raw []byte) []byte {
	catalog, err := rawjson.Parse(raw)
	if err != nil {
		return raw
	}
	entries := catalog.Array("models")
	if len(entries) == 0 {
		return raw
	}

	var template rawjson.Object
	templateRank := 0 // 3 = the balanced model, 2 = first listed model, 1 = first model
	hasSentinel := false
	c.mu.Lock()
	if c.models == nil {
		c.models = map[string]modelInfo{}
	}
	for _, entry := range entries {
		model, err := rawjson.Parse(entry)
		if err != nil {
			continue
		}
		slug := model.String("slug")
		if slug == Sentinel {
			hasSentinel = true
			continue
		}
		info := modelInfo{defaultEffort: model.String("default_reasoning_level")}
		for _, level := range model.Array("supported_reasoning_levels") {
			var l struct {
				Effort string `json:"effort"`
			}
			if json.Unmarshal(level, &l) == nil && l.Effort != "" {
				info.efforts = append(info.efforts, l.Effort)
			}
		}
		c.models[slug] = info

		rank := 1
		switch {
		case slug == cfg.ModelFor("codex", "balanced"):
			rank = 3
		case model.String("visibility") == "list":
			rank = 2
		}
		if rank > templateRank {
			template, templateRank = model, rank
		}
	}
	c.mu.Unlock()
	if hasSentinel || template == nil {
		return raw
	}

	template["slug"] = rawjson.Marshal(Sentinel)
	template["display_name"] = rawjson.Marshal("D1 Router")
	template["description"] = rawjson.Marshal("Decision-1 picks the cheapest model that can complete each turn.")
	template["visibility"] = rawjson.Marshal("list")
	template["supported_in_api"] = rawjson.Marshal(true)
	template["priority"] = rawjson.Marshal(0)
	template["upgrade"] = json.RawMessage("null")

	catalog["models"] = rawjson.EncodeArray(append([]json.RawMessage{template.Encode()}, entries...))
	return catalog.Encode()
}

// ApplyEffort sets reasoning.effort to the routed level for the model the turn landed on and
// returns the level sent, or "" when the router set none.
//
// A level the model does not support falls to that model's default. For a request with no
// reasoning object the level is only added when the catalog says the model supports it, so
// reasoning is never invented for a model whose capabilities are unknown. With no routed
// level the CLI's own effort is kept, lowered only if the model cannot accept it.
func (c *Catalog) ApplyEffort(b rawjson.Object, model, level string) string {
	if level == "" {
		c.ClampEffort(b, model)
		return ""
	}
	c.mu.Lock()
	info, known := c.models[model]
	c.mu.Unlock()
	reasoning, err := rawjson.Parse(b["reasoning"])
	if err != nil {
		if !known || !slices.Contains(info.efforts, level) {
			return ""
		}
		reasoning = rawjson.Object{}
	}
	reasoning["effort"] = rawjson.Marshal(level)
	b["reasoning"] = reasoning.Encode()
	c.ClampEffort(b, model)
	if sent, err := rawjson.Parse(b["reasoning"]); err == nil {
		return sent.String("effort")
	}
	return ""
}

// ClampEffort lowers a reasoning effort the routed model does not support to that model's
// default. Codex composes the request for the picker row, not for the model it lands on.
func (c *Catalog) ClampEffort(b rawjson.Object, model string) {
	c.mu.Lock()
	info, known := c.models[model]
	c.mu.Unlock()
	if !known || len(info.efforts) == 0 {
		return
	}
	reasoning, err := rawjson.Parse(b["reasoning"])
	if err != nil {
		return
	}
	effort := reasoning.String("effort")
	if effort == "" || slices.Contains(info.efforts, effort) {
		return
	}
	if info.defaultEffort == "" {
		delete(reasoning, "effort")
	} else {
		reasoning["effort"] = rawjson.Marshal(info.defaultEffort)
	}
	b["reasoning"] = reasoning.Encode()
}

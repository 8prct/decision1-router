package models

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		cli, id, family string
		version         []int
		ok              bool
	}{
		{"codex", "gpt-6.3-astra", "astra", []int{6, 3}, true},
		{"codex", "gpt-6-astra", "astra", []int{6}, true},
		{"codex", "gpt-6.2-sol", "sol", []int{6, 2}, true},
		{"codex", "gpt-6-luna", "luna", []int{6}, true},
		{"codex", "gpt-reserve", "", nil, false},
		{"codex", "codex-auto-review", "", nil, false},
		{"codex", "d1-router", "", nil, false},
		{"claude", "claude-opus-5-5", "opus", []int{5, 5}, true},
		{"claude", "claude-fable-5-2", "fable", []int{5, 2}, true},
		{"claude", "claude-haiku-4-5-20251001", "haiku", []int{4, 5}, true},
		{"claude", "claude-sonnet-5", "sonnet", []int{5}, true},
		{"claude", "claude-opus-5-5[1m]", "", nil, false},
		{"claude", "gpt-6.3-astra", "", nil, false},
		{"codex", "claude-opus-5-5", "", nil, false},
	}
	for _, c := range cases {
		family, version, ok := Parse(c.cli, c.id)
		if family != c.family || !slices.Equal(version, c.version) || ok != c.ok {
			t.Errorf("Parse(%q, %q) = %q %v %v, want %q %v %v", c.cli, c.id, family, version, ok, c.family, c.version, c.ok)
		}
	}
}

func TestNewestFollowsTheFamily(t *testing.T) {
	var c Catalog
	c.Set("codex", []string{"gpt-6.3-astra", "gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-sol", "gpt-6-astra", "gpt-6-luna", "gpt-reserve"})
	cases := map[string]string{
		"gpt-6.2-astra": "gpt-6.3-astra", // a newer Astra is listed
		"gpt-6-astra":   "gpt-6.3-astra",
		"gpt-6.2-sol":   "gpt-6.2-sol", // already the newest Sol
		"gpt-6.1-sol":   "gpt-6.2-sol",
		"gpt-6-luna":    "gpt-6-luna",
		"gpt-reserve":   "gpt-reserve", // no family: used as given
		"gpt-7-nova":    "gpt-7-nova",  // family not listed: used as given
	}
	for configured, want := range cases {
		if got := c.Newest("codex", configured); got != want {
			t.Errorf("Newest(%q) = %q, want %q", configured, got, want)
		}
	}
}

func TestNewestNeverDowngrades(t *testing.T) {
	var c Catalog
	c.Set("codex", []string{"gpt-6.2-astra"})
	if got := c.Newest("codex", "gpt-6.3-astra"); got != "gpt-6.3-astra" {
		t.Errorf("got %q; a configured model newer than anything listed is kept", got)
	}
}

func TestNewestComparesVersionsNumerically(t *testing.T) {
	var c Catalog
	c.Set("codex", []string{"gpt-6.9-astra", "gpt-6.10-astra", "gpt-7-astra"})
	if got := c.Newest("codex", "gpt-6.2-astra"); got != "gpt-7-astra" {
		t.Errorf("got %q, want gpt-7-astra", got)
	}
	c.Set("codex", []string{"gpt-6.9-astra", "gpt-6.10-astra"})
	if got := c.Newest("codex", "gpt-6.2-astra"); got != "gpt-6.10-astra" {
		t.Errorf("got %q; 6.10 is newer than 6.9", got)
	}
	c.Set("codex", []string{"gpt-6-astra", "gpt-6.0-astra"})
	if got := c.Newest("codex", "gpt-6-astra"); got != "gpt-6-astra" {
		t.Errorf("got %q; 6.0 is the same version as 6 and must not count as newer", got)
	}
}

func TestNewestClaude(t *testing.T) {
	var c Catalog
	c.Set("claude", []string{"claude-opus-5-5", "claude-opus-5-6", "claude-sonnet-5-5", "claude-haiku-4-5-20251001", "claude-haiku-5-5", "claude-fable-5-2"})
	cases := map[string]string{
		"claude-opus-5-5":   "claude-opus-5-6",
		"claude-sonnet-5-5": "claude-sonnet-5-5",
		"claude-haiku-5-5":  "claude-haiku-5-5",
		"claude-fable-5-2":  "claude-fable-5-2",
	}
	for configured, want := range cases {
		if got := c.Newest("claude", configured); got != want {
			t.Errorf("Newest(%q) = %q, want %q", configured, got, want)
		}
	}
	if got := c.Newest("codex", "gpt-6.2-astra"); got != "gpt-6.2-astra" {
		t.Errorf("each CLI has its own list: %q", got)
	}
}

func TestNewestWithoutAList(t *testing.T) {
	var c Catalog
	if got := c.Newest("codex", "gpt-6.2-astra"); got != "gpt-6.2-astra" {
		t.Errorf("with no list yet the configured model is used, got %q", got)
	}
	var nilCatalog *Catalog
	if got := nilCatalog.Newest("codex", "gpt-6.2-astra"); got != "gpt-6.2-astra" {
		t.Errorf("a nil catalog follows nothing, got %q", got)
	}
}

func TestSaveAndLoadKeepTheListBetweenRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "models.json")
	var first Catalog
	first.Set("codex", []string{"gpt-6.3-astra", "gpt-6.2-astra"})
	first.Set("claude", []string{"claude-opus-5-6"})
	if err := first.Save(path); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o", info.Mode().Perm())
	}
	var second Catalog
	second.Load(path)
	if got := second.Newest("codex", "gpt-6.2-astra"); got != "gpt-6.3-astra" {
		t.Errorf("after loading: %q", got)
	}
	if got := second.Newest("claude", "claude-opus-5-5"); got != "claude-opus-5-6" {
		t.Errorf("after loading: %q", got)
	}
	// A list seen this run replaces the saved one for that CLI only.
	second.Set("codex", []string{"gpt-6.2-astra"})
	if got := second.Newest("codex", "gpt-6.2-astra"); got != "gpt-6.2-astra" {
		t.Errorf("a fresh list must replace the saved one: %q", got)
	}
	var missing Catalog
	missing.Load(filepath.Join(t.TempDir(), "absent.json"))
	if got := missing.Newest("codex", "gpt-6.2-astra"); got != "gpt-6.2-astra" {
		t.Errorf("a missing file is no list: %q", got)
	}
	os.WriteFile(path, []byte("{broken"), 0o600)
	var broken Catalog
	broken.Load(path)
	if got := broken.Newest("codex", "gpt-6.2-astra"); got != "gpt-6.2-astra" {
		t.Errorf("a corrupt file is no list: %q", got)
	}
}

func TestCodexCacheSeed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models_cache.json")
	os.WriteFile(path, []byte(`{"models":[
		{"slug":"gpt-6.3-astra","visibility":"list","supported_in_api":true},
		{"slug":"gpt-6.4-astra","visibility":"hide","supported_in_api":true},
		{"slug":"gpt-6.5-astra","visibility":"list","supported_in_api":false},
		{"slug":"gpt-6.2-astra","visibility":"list"}]}`), 0o600)
	ids := CodexCacheIDs(path)
	if !slices.Equal(ids, []string{"gpt-6.3-astra", "gpt-6.2-astra"}) {
		t.Errorf("ids = %v; hidden models and ones not usable through the API are left out", ids)
	}
	if got := CodexCacheIDs(filepath.Join(t.TempDir(), "absent.json")); got != nil {
		t.Errorf("missing file: %v", got)
	}
}

// Package models follows model families: given the models a CLI's account offers, it
// replaces a configured model with the newest listed model of the same family, so a tier
// set to "gpt-6.2-astra" moves to "gpt-6.3-astra" the day that model appears.
package models

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

var (
	// gpt-6.3-astra, gpt-6-luna
	codexID = regexp.MustCompile(`^gpt-(\d+(?:\.\d+)*)-([a-z]+)$`)
	// claude-opus-5-5, claude-sonnet-5, claude-haiku-4-5-20251001 (a dated snapshot)
	claudeID = regexp.MustCompile(`^claude-([a-z]+)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?$`)
)

// Parse splits a model id into its family and version for the given CLI ("claude" or
// "codex"). ok is false for an id that names no family, such as gpt-reserve.
func Parse(cli, id string) (family string, version []int, ok bool) {
	switch cli {
	case "codex":
		m := codexID.FindStringSubmatch(id)
		if m == nil {
			return "", nil, false
		}
		for _, part := range strings.Split(m[1], ".") {
			n, _ := strconv.Atoi(part)
			version = append(version, n)
		}
		return m[2], version, true
	case "claude":
		m := claudeID.FindStringSubmatch(id)
		if m == nil {
			return "", nil, false
		}
		major, _ := strconv.Atoi(m[2])
		version = []int{major}
		if m[3] != "" {
			minor, _ := strconv.Atoi(m[3])
			version = append(version, minor)
		}
		return m[1], version, true
	}
	return "", nil, false
}

// compare orders versions numerically, treating missing parts as zero, so 6 equals 6.0
// and 6.10 is newer than 6.9.
func compare(a, b []int) int {
	for i := 0; i < max(len(a), len(b)); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// Catalog holds, per CLI, the model ids the account offers.
type Catalog struct {
	mu    sync.Mutex
	byCLI map[string][]string
}

// Set records the models a CLI's account currently offers, replacing any earlier list.
func (c *Catalog) Set(cli string, ids []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byCLI == nil {
		c.byCLI = map[string][]string{}
	}
	c.byCLI[cli] = append([]string(nil), ids...)
}

// Newest returns the newest listed model in the same family as configured, or configured
// itself when nothing newer is listed, the id names no family, or there is no list yet. It
// never returns an older model than the one configured.
func (c *Catalog) Newest(cli, configured string) string {
	if c == nil {
		return configured
	}
	family, best, ok := Parse(cli, configured)
	if !ok {
		return configured
	}
	c.mu.Lock()
	ids := c.byCLI[cli]
	c.mu.Unlock()
	newest := configured
	for _, id := range ids {
		f, version, ok := Parse(cli, id)
		if ok && f == family && compare(version, best) > 0 {
			newest, best = id, version
		}
	}
	return newest
}

// Save writes the lists to disk so the next launch starts from what was last seen, before
// the CLI has fetched its own list.
func (c *Catalog) Save(path string) error {
	c.mu.Lock()
	data, err := json.Marshal(c.byCLI)
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Load reads lists saved by Save. A missing or unreadable file leaves the catalog as it is.
func (c *Catalog) Load(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var saved map[string][]string
	if json.Unmarshal(data, &saved) != nil {
		return
	}
	for cli, ids := range saved {
		c.Set(cli, ids)
	}
}

// CodexCacheIDs reads the model list Codex keeps in its own cache file
// (~/.codex/models_cache.json): the models shown in its picker and usable through the API.
func CodexCacheIDs(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return CodexListedIDs(data)
}

// CodexListedIDs extracts the usable models from a Codex model catalog response.
func CodexListedIDs(catalog []byte) []string {
	var parsed struct {
		Models []struct {
			Slug           string `json:"slug"`
			Visibility     string `json:"visibility"`
			SupportedInAPI *bool  `json:"supported_in_api"`
		} `json:"models"`
	}
	if json.Unmarshal(catalog, &parsed) != nil {
		return nil
	}
	var ids []string
	for _, m := range parsed.Models {
		if m.Slug == "" || m.Visibility != "list" || (m.SupportedInAPI != nil && !*m.SupportedInAPI) {
			continue
		}
		ids = append(ids, m.Slug)
	}
	return ids
}

// ClaudeListedIDs extracts the model ids from an Anthropic /v1/models response.
func ClaudeListedIDs(list []byte) []string {
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(list, &parsed) != nil {
		return nil
	}
	var ids []string
	for _, m := range parsed.Data {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

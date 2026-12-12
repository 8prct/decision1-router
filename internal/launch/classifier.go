package launch

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/models"
)

// Classifier resolves which classifier this session will use from the user's choice and the
// keys they have. When it cannot (no key for the chosen classifier), it says what is missing
// and that the CLI will start without routing, and returns false: a missing key must never
// stop the CLI from launching.
func Classifier(cfg *config.Config, choice, cli string, stderr io.Writer) (config.Target, bool) {
	target, err := cfg.Resolve(choice, config.LoadKeys())
	if err != nil {
		fmt.Fprintf(stderr, "[d1] %v - starting %s without routing\n"+
			"[d1] keys are read from the environment and ~/.config/d1-router/env\n", err, cli)
		return config.Target{}, false
	}
	return target, true
}

// Models returns the model lists a session starts from, before the CLI fetches its own:
// the lists saved by the last session at savedPath, with Codex's own cached list
// (~/.codex/models_cache.json) taking precedence for Codex because Codex refreshes it.
func Models(savedPath string) *models.Catalog {
	catalog := &models.Catalog{}
	catalog.Load(savedPath)
	home, _ := os.UserHomeDir()
	if ids := models.CodexCacheIDs(filepath.Join(home, ".codex", "models_cache.json")); len(ids) > 0 {
		catalog.Set("codex", ids)
	}
	return catalog
}

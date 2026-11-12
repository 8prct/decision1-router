package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("D1_CONFIG", path)
	return path
}

func TestDefaultMatchesEmbeddedTOML(t *testing.T) {
	c := Default()
	if c.Classifier.Model != "microsoft/microsoft-decision-1" {
		t.Errorf("model = %q", c.Classifier.Model)
	}
	if c.Classifier.Endpoint != "https://openrouter.ai/api/alpha/decisions" {
		t.Errorf("endpoint = %q", c.Classifier.Endpoint)
	}
	if c.Classifier.TimeoutMS != 1500 || c.Classifier.DeadlineMS != 3000 || c.Classifier.MaxRetries != 1 {
		t.Errorf("classifier timings = %+v", c.Classifier)
	}
	if c.Policy.MinConfidence != 0.3 {
		t.Errorf("min confidence = %v", c.Policy.MinConfidence)
	}
	if c.Policy.DowngradeMaxContextTokens != 20000 {
		t.Errorf("downgrade max = %v", c.Policy.DowngradeMaxContextTokens)
	}
	if c.Policy.UncertainCeiling != "balanced" || c.Policy.DefaultTier != "strong" || c.Policy.AllowLong {
		t.Errorf("policy = %+v", c.Policy)
	}
	if !c.Log.LogPrompts {
		t.Error("log_prompts should default to true")
	}
	if c.Tiers["fast"].Claude != "claude-haiku-5-5" {
		t.Errorf("fast claude = %q", c.Tiers["fast"].Claude)
	}
	if c.Tiers["strong"].Codex != "gpt-5.6-sol" {
		t.Errorf("strong codex = %q", c.Tiers["strong"].Codex)
	}
	if c.Tiers["fast"].Thinking || c.Tiers["fast"].Effort {
		t.Error("fast tier should not declare thinking or effort")
	}
	if !c.Tiers["strong"].Thinking || !c.Tiers["strong"].Effort {
		t.Error("strong tier should declare thinking and effort")
	}
	for _, name := range TierNames {
		tier := c.Tiers[name]
		if tier.Name != name || tier.Claude == "" || tier.Codex == "" || len(tier.Aliases) == 0 || tier.What == "" {
			t.Errorf("tier %s incomplete: %+v", name, tier)
		}
	}
	if c.Questions.Tier == "" || c.Questions.TaskComplexity == "" ||
		c.Questions.ReasoningRequired == "" || c.Questions.ToolComplexity == "" {
		t.Errorf("questions incomplete: %+v", c.Questions)
	}
}

func TestLoadMissingFileIsDefault(t *testing.T) {
	t.Setenv("D1_CONFIG", filepath.Join(t.TempDir(), "absent.toml"))
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Policy.MinConfidence != 0.3 {
		t.Errorf("min confidence = %v", c.Policy.MinConfidence)
	}
}

func TestLoadPartialFileKeepsDefaults(t *testing.T) {
	writeConfig(t, "[policy]\nmin_confidence = 0.5\n\n[tiers.fast]\nclaude = \"my-haiku\"\n")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Policy.MinConfidence != 0.5 {
		t.Errorf("min confidence = %v", c.Policy.MinConfidence)
	}
	if c.Policy.DowngradeMaxContextTokens != 20000 {
		t.Errorf("sibling key lost: %v", c.Policy.DowngradeMaxContextTokens)
	}
	if c.Tiers["balanced"].Claude != "claude-sonnet-5-5" {
		t.Errorf("balanced claude = %q", c.Tiers["balanced"].Claude)
	}
	if c.Tiers["fast"].Claude != "my-haiku" {
		t.Errorf("fast claude = %q", c.Tiers["fast"].Claude)
	}
	if c.Tiers["fast"].Codex != "gpt-5.6-luna" {
		t.Errorf("partial tier lost its other fields: %+v", c.Tiers["fast"])
	}
}

func TestLoadMalformedFileErrors(t *testing.T) {
	path := writeConfig(t, "[policy]\nmin_confidence = \"high\"\n")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("want error naming %s, got %v", path, err)
	}
}

func TestLoadUnknownKeyErrors(t *testing.T) {
	writeConfig(t, "[policy]\nmin_confidense = 0.5\n")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "min_confidense") {
		t.Fatalf("want error naming the unknown key, got %v", err)
	}
}

func TestLoadRejectsUnknownTierNames(t *testing.T) {
	writeConfig(t, "[policy]\ndefault_tier = \"huge\"\n")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "huge") {
		t.Fatalf("want error naming the bad tier, got %v", err)
	}
}

func TestAvailableHidesLongUnlessAllowed(t *testing.T) {
	c := Default()
	if got := strings.Join(c.Available(), ","); got != "fast,balanced,strong" {
		t.Errorf("available = %s", got)
	}
	c.Policy.AllowLong = true
	if got := strings.Join(c.Available(), ","); got != "fast,balanced,strong,long" {
		t.Errorf("available = %s", got)
	}
}

func TestRankAndModelFor(t *testing.T) {
	if Rank("fast") != 0 || Rank("long") != 3 || Rank("nope") != -1 {
		t.Error("rank order wrong")
	}
	c := Default()
	if c.ModelFor("claude", "balanced") != "claude-sonnet-5-5" || c.ModelFor("codex", "balanced") != "gpt-5.6-terra" {
		t.Error("ModelFor wrong")
	}
	if c.ModelFor("claude", "nope") != "" {
		t.Error("unknown tier should map to empty model")
	}
}

func TestAPIKeyPrecedence(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(cwd)
	userEnv := filepath.Join(home, ".config", "d1-router", "env")
	if err := os.MkdirAll(filepath.Dir(userEnv), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("OPENROUTER_API_KEY", "")
	if got := APIKey(); got != "" {
		t.Errorf("no key anywhere: got %q", got)
	}

	os.WriteFile(userEnv, []byte("# comment\nOTHER=1\nexport OPENROUTER_API_KEY=from-user\n"), 0o600)
	if got := APIKey(); got != "from-user" {
		t.Errorf("user env file: got %q", got)
	}

	os.WriteFile(filepath.Join(cwd, ".env"), []byte("OPENROUTER_API_KEY=from-dotenv\n"), 0o600)
	if got := APIKey(); got != "from-user" {
		t.Errorf("a .env in the working directory must be ignored: got %q", got)
	}

	os.WriteFile(userEnv, []byte("OPENROUTER_API_KEY=\"quoted\"\n"), 0o600)
	if got := APIKey(); got != "quoted" {
		t.Errorf("quotes should be stripped: got %q", got)
	}

	t.Setenv("OPENROUTER_API_KEY", "from-process")
	if got := APIKey(); got != "from-process" {
		t.Errorf("process env should win: got %q", got)
	}
}

func TestEffortDefaults(t *testing.T) {
	e := Default().Effort
	if !e.Enabled || strings.Join(e.Levels, ",") != "low,medium,high" ||
		len(e.Thresholds) != 2 || e.Thresholds[0] != 0.35 || e.Thresholds[1] != 0.65 {
		t.Errorf("effort defaults = %+v", e)
	}
}

func TestEffortOverride(t *testing.T) {
	writeConfig(t, "[effort]\nlevels = [\"low\", \"medium\", \"high\", \"xhigh\"]\nthresholds = [0.2, 0.5, 0.8]\n")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Effort.Levels) != 4 || c.Effort.Thresholds[2] != 0.8 || !c.Effort.Enabled {
		t.Errorf("effort = %+v", c.Effort)
	}
	writeConfig(t, "[effort]\nenabled = false\n")
	if c, err = Load(); err != nil || c.Effort.Enabled {
		t.Errorf("effort = %+v, err %v", c.Effort, err)
	}
}

func TestEffortRejectsInvalidShapes(t *testing.T) {
	for name, body := range map[string]string{
		"too few thresholds":  "[effort]\nlevels = [\"low\", \"medium\", \"high\"]\nthresholds = [0.5]\n",
		"too many thresholds": "[effort]\nthresholds = [0.1, 0.5, 0.9]\n",
		"not ascending":       "[effort]\nthresholds = [0.65, 0.35]\n",
		"equal thresholds":    "[effort]\nthresholds = [0.5, 0.5]\n",
		"above one":           "[effort]\nthresholds = [0.5, 1.5]\n",
		"negative":            "[effort]\nthresholds = [-0.1, 0.5]\n",
		"no levels":           "[effort]\nlevels = []\nthresholds = []\n",
		"blank level":         "[effort]\nlevels = [\"low\", \"\", \"high\"]\n",
	} {
		path := writeConfig(t, body)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "effort") {
			t.Errorf("%s: want an error naming the file and the effort section, got %v", name, err)
		}
	}
	// A disabled section is not validated, so a half-edited one cannot stop the CLI launching.
	writeConfig(t, "[effort]\nenabled = false\nthresholds = [0.9, 0.1]\n")
	if _, err := Load(); err != nil {
		t.Errorf("disabled effort section should not be validated: %v", err)
	}
}

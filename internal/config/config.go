// Package config holds every routing knob: tiers, thresholds, classifier settings and wording.
package config

import (
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

//go:embed default.toml
var DefaultTOML string

// TierNames lists the tiers cheapest first; the index is the tier's rank.
var TierNames = []string{"fast", "balanced", "strong", "long"}

// ComplexityScale is the ordered scale for the three score questions, lowest first.
var ComplexityScale = []string{
	"None", "Very low", "Low", "Some", "Moderate",
	"Moderate to high", "High", "Very high", "Severe", "Extreme",
}

// Rank is the position of a tier in TierNames, or -1 if it is not a tier.
func Rank(tier string) int { return slices.Index(TierNames, tier) }

type Tier struct {
	Name     string   `toml:"-"`
	Claude   string   `toml:"claude"`
	Codex    string   `toml:"codex"`
	Thinking bool     `toml:"thinking"`
	Effort   bool     `toml:"effort"`
	Aliases  []string `toml:"aliases"`
	What     string   `toml:"what"`
	Signals  []string `toml:"signals"`
	NotFor   string   `toml:"not_for"`
}

type Classifier struct {
	Model      string `toml:"model"`
	Endpoint   string `toml:"endpoint"`
	TimeoutMS  int    `toml:"timeout_ms"`
	DeadlineMS int    `toml:"deadline_ms"`
	MaxRetries int    `toml:"max_retries"`
}

type Policy struct {
	MinConfidence             float64 `toml:"min_confidence"`
	UncertainCeiling          string  `toml:"uncertain_ceiling"`
	DowngradeMaxContextTokens int     `toml:"downgrade_max_context_tokens"`
	DefaultTier               string  `toml:"default_tier"`
	AllowLong                 bool    `toml:"allow_long"`
}

// EffortRouting maps the classifier's reasoning score to an effort level.
type EffortRouting struct {
	Enabled bool `toml:"enabled"`
	// Levels are listed lowest first. Thresholds[i] is the reasoning score (0..1) at which
	// Levels[i+1] starts, so there is one fewer threshold than levels.
	Levels     []string  `toml:"levels"`
	Thresholds []float64 `toml:"thresholds"`
}

func (e EffortRouting) validate() error {
	if !e.Enabled {
		return nil
	}
	if len(e.Levels) == 0 {
		return errors.New("effort.levels must list at least one level")
	}
	for _, level := range e.Levels {
		if strings.TrimSpace(level) == "" {
			return errors.New("effort.levels must not contain an empty name")
		}
	}
	if len(e.Thresholds) != len(e.Levels)-1 {
		return fmt.Errorf("effort.thresholds needs %d values for %d levels, got %d",
			len(e.Levels)-1, len(e.Levels), len(e.Thresholds))
	}
	previous := -1.0
	for _, t := range e.Thresholds {
		if t < 0 || t > 1 {
			return fmt.Errorf("effort.thresholds value %v is outside 0..1", t)
		}
		if t <= previous {
			return errors.New("effort.thresholds must be in strictly ascending order")
		}
		previous = t
	}
	return nil
}

type Log struct {
	LogPrompts bool `toml:"log_prompts"`
}

type Questions struct {
	Tier              string `toml:"tier"`
	TaskComplexity    string `toml:"task_complexity"`
	ReasoningRequired string `toml:"reasoning_required"`
	ToolComplexity    string `toml:"tool_complexity"`
}

// tierTable is a struct rather than a map so a user file that sets one field of one tier
// merges into the defaults instead of replacing the whole tier.
type tierTable struct {
	Fast     Tier `toml:"fast"`
	Balanced Tier `toml:"balanced"`
	Strong   Tier `toml:"strong"`
	Long     Tier `toml:"long"`
}

type Config struct {
	Classifier Classifier      `toml:"classifier"`
	Policy     Policy          `toml:"policy"`
	Effort     EffortRouting   `toml:"effort"`
	Log        Log             `toml:"log"`
	TierTable  tierTable       `toml:"tiers"`
	Questions  Questions       `toml:"questions"`
	Tiers      map[string]Tier `toml:"-"`
}

func (c *Config) finish() {
	c.Tiers = map[string]Tier{
		"fast": c.TierTable.Fast, "balanced": c.TierTable.Balanced,
		"strong": c.TierTable.Strong, "long": c.TierTable.Long,
	}
	for name, tier := range c.Tiers {
		tier.Name = name
		c.Tiers[name] = tier
	}
}

// Default is the built-in configuration.
func Default() *Config {
	c := &Config{}
	if _, err := toml.Decode(DefaultTOML, c); err != nil {
		panic("embedded default.toml is invalid: " + err.Error())
	}
	c.finish()
	return c
}

// Path is where the user's config file lives.
func Path() string {
	if p := os.Getenv("D1_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(userDir(), "config.toml")
}

func userDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "d1-router")
}

// Load reads the user's config on top of the defaults. A missing file is not an error.
func Load() (*Config, error) {
	c := Default()
	path := Path()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	md, err := toml.Decode(string(data), c)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if extra := md.Undecoded(); len(extra) > 0 {
		keys := make([]string, len(extra))
		for i, k := range extra {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("%s: unknown keys: %s", path, strings.Join(keys, ", "))
	}
	c.finish()
	for key, tier := range map[string]string{
		"policy.default_tier":      c.Policy.DefaultTier,
		"policy.uncertain_ceiling": c.Policy.UncertainCeiling,
	} {
		if Rank(tier) < 0 {
			return nil, fmt.Errorf("%s: %s = %q is not one of %s", path, key, tier, strings.Join(TierNames, ", "))
		}
	}
	if err := c.Effort.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Available lists the tiers routing may choose, cheapest first.
func (c *Config) Available() []string {
	out := []string{}
	for _, name := range TierNames {
		if name != "long" || c.Policy.AllowLong {
			out = append(out, name)
		}
	}
	return out
}

// ModelFor is the model id a tier maps to for "claude" or "codex", or "" if unknown.
func (c *Config) ModelFor(cli, tier string) string {
	t, ok := c.Tiers[tier]
	if !ok {
		return ""
	}
	if cli == "codex" {
		return t.Codex
	}
	return t.Claude
}

const keyName = "OPENROUTER_API_KEY"

// APIKey finds the OpenRouter key: process environment, then the user env file. A ./.env is
// deliberately not read: a cloned repository could ship one, and its key would then have
// every prompt classified under someone else's account.
func APIKey() string {
	if v := os.Getenv(keyName); v != "" {
		return v
	}
	return keyFromFile(filepath.Join(userDir(), "env"))
}

func keyFromFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
		name, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(name) != keyName {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		return value
	}
	return ""
}

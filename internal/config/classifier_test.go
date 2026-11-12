package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	orKey = "or-secret"
	tsKey = "ts-secret"
)

var resolveCases = []struct {
	name     string
	choice   string
	keys     Keys
	want     string // classifier name, "" when an error is expected
	provider string
	errHas   []string
}{
	{"auto with an OpenRouter key", "auto", Keys{OpenRouter: orKey}, "decision-1", "OpenRouter", nil},
	{"auto with both keys", "auto", Keys{OpenRouter: orKey, TypeSafe: tsKey}, "decision-1", "OpenRouter", nil},
	{"auto with only a TypeSafe key", "auto", Keys{TypeSafe: tsKey}, "jev", "TypeSafe", nil},
	{"auto with no keys", "auto", Keys{}, "", "", []string{"OPENROUTER_API_KEY", "JEV_API_KEY"}},
	{"decision-1 with an OpenRouter key", "decision-1", Keys{OpenRouter: orKey}, "decision-1", "OpenRouter", nil},
	{"decision-1 with both keys", "decision-1", Keys{OpenRouter: orKey, TypeSafe: tsKey}, "decision-1", "OpenRouter", nil},
	{"decision-1 with only a TypeSafe key", "decision-1", Keys{TypeSafe: tsKey}, "", "", []string{"OPENROUTER_API_KEY"}},
	{"jev with a TypeSafe key", "jev", Keys{TypeSafe: tsKey}, "jev", "TypeSafe", nil},
	{"jev with both keys goes direct", "jev", Keys{OpenRouter: orKey, TypeSafe: tsKey}, "jev", "TypeSafe", nil},
	{"jev with only an OpenRouter key", "jev", Keys{OpenRouter: orKey}, "jev", "OpenRouter", nil},
	{"jev with no keys", "jev", Keys{}, "", "", []string{"JEV_API_KEY", "OPENROUTER_API_KEY"}},
	{"unknown classifier", "gpt", Keys{OpenRouter: orKey, TypeSafe: tsKey}, "", "", []string{"gpt", "auto, decision-1, jev"}},
}

func TestResolve(t *testing.T) {
	cfg := Default()
	for _, c := range resolveCases {
		got, err := cfg.Resolve(c.choice, c.keys)
		if c.want == "" {
			if err == nil {
				t.Errorf("%s: want an error, got %+v", c.name, got)
				continue
			}
			for _, want := range c.errHas {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%s: error %q lacks %q", c.name, err, want)
				}
			}
			if strings.Contains(err.Error(), orKey) || strings.Contains(err.Error(), tsKey) {
				t.Errorf("%s: error leaks a key value: %q", c.name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got.Name != c.want || got.Provider != c.provider {
			t.Errorf("%s: got %s via %s, want %s via %s", c.name, got.Name, got.Provider, c.want, c.provider)
		}
		wantLabel := map[string]string{"decision-1": "Decision-1", "jev": "Jev"}[c.want]
		if got.Label != wantLabel {
			t.Errorf("%s: label = %q", c.name, got.Label)
		}
		var wantModel string
		switch {
		case c.want == "decision-1":
			wantModel = "microsoft/microsoft-decision-1"
		case c.provider == "TypeSafe":
			wantModel = "jev-latest"
		default:
			wantModel = "typesafe/jev-1.13"
		}
		if got.Model != wantModel {
			t.Errorf("%s: model = %q, want %q", c.name, got.Model, wantModel)
		}
	}
}

// A key must only ever travel to the provider that issued it.
func TestResolveKeysNeverCross(t *testing.T) {
	cfg := Default()
	for _, c := range resolveCases {
		got, err := cfg.Resolve(c.choice, c.keys)
		if err != nil {
			continue
		}
		switch got.Provider {
		case "TypeSafe":
			if got.Key != tsKey || got.Endpoint != "https://api.typesafe.ai/v1/systemone" || got.KeyName != "JEV_API_KEY" {
				t.Errorf("%s: TypeSafe target = %+v", c.name, got)
			}
		case "OpenRouter":
			if got.Key != orKey || got.Endpoint != "https://openrouter.ai/api/alpha/decisions" || got.KeyName != "OPENROUTER_API_KEY" {
				t.Errorf("%s: OpenRouter target = %+v", c.name, got)
			}
		default:
			t.Errorf("%s: unknown provider %q", c.name, got.Provider)
		}
	}
}

func TestResolveChoiceBeatsConfig(t *testing.T) {
	cfg := Default()
	cfg.Classifier.Use = "decision-1"
	both := Keys{OpenRouter: orKey, TypeSafe: tsKey}
	for choice, want := range map[string]string{"jev": "jev", "": "decision-1", " JEV ": "jev", "Decision-1": "decision-1"} {
		got, err := cfg.Resolve(choice, both)
		if err != nil || got.Name != want {
			t.Errorf("choice %q: got %q, %v; want %q", choice, got.Name, err, want)
		}
	}
	cfg.Classifier.Use = "jev"
	if got, err := cfg.Resolve("", both); err != nil || got.Name != "jev" {
		t.Errorf("config choice: got %q, %v", got.Name, err)
	}
	cfg.Classifier.Use = ""
	if got, err := cfg.Resolve("", both); err != nil || got.Name != "decision-1" {
		t.Errorf("an empty setting means auto: got %q, %v", got.Name, err)
	}
}

func TestResolveUsesConfiguredModelsAndEndpoints(t *testing.T) {
	cfg := Default()
	cfg.Classifier.Decision1Model = "d1-custom"
	cfg.Classifier.JevModel = "jev-9"
	cfg.Classifier.JevOpenRouterModel = "typesafe/jev-9"
	cfg.Classifier.OpenRouterEndpoint = "http://or.test/decisions"
	cfg.Classifier.TypeSafeEndpoint = "http://ts.test/systemone"
	cases := []struct {
		choice          string
		keys            Keys
		model, endpoint string
	}{
		{"decision-1", Keys{OpenRouter: orKey}, "d1-custom", "http://or.test/decisions"},
		{"jev", Keys{TypeSafe: tsKey}, "jev-9", "http://ts.test/systemone"},
		{"jev", Keys{OpenRouter: orKey}, "typesafe/jev-9", "http://or.test/decisions"},
	}
	for _, c := range cases {
		got, err := cfg.Resolve(c.choice, c.keys)
		if err != nil || got.Model != c.model || got.Endpoint != c.endpoint {
			t.Errorf("%s: got %+v, %v", c.choice, got, err)
		}
	}
}

func TestValidChoice(t *testing.T) {
	for _, ok := range []string{"auto", "decision-1", "jev", " Jev ", "DECISION-1"} {
		if !ValidChoice(ok) {
			t.Errorf("ValidChoice(%q) should be true", ok)
		}
	}
	for _, bad := range []string{"jevv", "decision1", "", "  "} {
		if ValidChoice(bad) {
			t.Errorf("ValidChoice(%q) should be false", bad)
		}
	}
}

func TestChoice(t *testing.T) {
	t.Setenv("D1_CLASSIFIER", "")
	if got := Choice(""); got != "" {
		t.Errorf("nothing set: %q", got)
	}
	t.Setenv("D1_CLASSIFIER", "jev")
	if got := Choice(""); got != "jev" {
		t.Errorf("env: %q", got)
	}
	if got := Choice("decision-1"); got != "decision-1" {
		t.Errorf("flag should beat the environment: %q", got)
	}
}

func TestLoadKeysPrecedence(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(cwd)
	for _, name := range []string{"OPENROUTER_API_KEY", "JEV_API_KEY", "TYPESAFE_API_KEY"} {
		t.Setenv(name, "")
	}
	userEnv := filepath.Join(home, ".config", "d1-router", "env")
	jevEnv := filepath.Join(home, ".jev-router.env")
	if err := os.MkdirAll(filepath.Dir(userEnv), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string, want Keys) {
		t.Helper()
		if got := LoadKeys(); got != want {
			t.Errorf("%s: got %+v, want %+v", when, got, want)
		}
	}

	check("no keys anywhere", Keys{})

	write(filepath.Join(cwd, ".env"), "OPENROUTER_API_KEY=from-dotenv\nJEV_API_KEY=from-dotenv\n")
	check("a .env in the working directory is ignored", Keys{})

	write(jevEnv, "OPENROUTER_API_KEY=not-read-from-here\nTYPESAFE_API_KEY=jev-file-typesafe\n")
	check("jev-router's file supplies only a TypeSafe key", Keys{TypeSafe: "jev-file-typesafe"})

	write(jevEnv, "TYPESAFE_API_KEY=jev-file-typesafe\nJEV_API_KEY=\"jev-file-jev\"\n")
	check("JEV_API_KEY beats TYPESAFE_API_KEY within a file", Keys{TypeSafe: "jev-file-jev"})

	write(userEnv, "# comment\nexport OPENROUTER_API_KEY=user-or\nTYPESAFE_API_KEY=user-ts\n")
	check("the d1 env file beats jev-router's", Keys{OpenRouter: "user-or", TypeSafe: "user-ts"})

	t.Setenv("TYPESAFE_API_KEY", "env-ts")
	check("the environment beats files", Keys{OpenRouter: "user-or", TypeSafe: "env-ts"})

	t.Setenv("JEV_API_KEY", "env-jev")
	t.Setenv("OPENROUTER_API_KEY", "env-or")
	check("JEV_API_KEY beats TYPESAFE_API_KEY in the environment", Keys{OpenRouter: "env-or", TypeSafe: "env-jev"})
}

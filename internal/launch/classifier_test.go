package launch

import (
	"bytes"
	"strings"
	"testing"

	"github.com/8prct/decision1-router/internal/config"
)

func noKeys(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	for _, name := range []string{"OPENROUTER_API_KEY", "JEV_API_KEY", "TYPESAFE_API_KEY"} {
		t.Setenv(name, "")
	}
}

func TestClassifierExplainsAMissingKey(t *testing.T) {
	noKeys(t)
	var stderr bytes.Buffer
	if _, ok := Classifier(config.Default(), "jev", "Claude Code", &stderr); ok {
		t.Fatal("jev with no keys should not resolve")
	}
	got := stderr.String()
	for _, want := range []string{"[d1]", "JEV_API_KEY", "starting Claude Code without routing", "~/.config/d1-router/env"} {
		if !strings.Contains(got, want) {
			t.Errorf("message %q lacks %q", got, want)
		}
	}

	stderr.Reset()
	if _, ok := Classifier(config.Default(), "", "Codex", &stderr); ok {
		t.Fatal("no keys at all should not resolve")
	}
	if got := stderr.String(); !strings.Contains(got, "OPENROUTER_API_KEY") || !strings.Contains(got, "starting Codex without routing") {
		t.Errorf("message = %q", got)
	}
}

func TestClassifierResolvesFromKeysAndChoice(t *testing.T) {
	noKeys(t)
	t.Setenv("JEV_API_KEY", "ts-secret")
	var stderr bytes.Buffer
	target, ok := Classifier(config.Default(), "", "Claude Code", &stderr)
	if !ok || target.Name != "jev" || target.Provider != "TypeSafe" || target.Key != "ts-secret" {
		t.Errorf("only a TypeSafe key should mean Jev automatically: %+v, ok=%v", target, ok)
	}
	if stderr.Len() != 0 {
		t.Errorf("a successful resolution should be silent, got %q", stderr.String())
	}

	t.Setenv("OPENROUTER_API_KEY", "or-secret")
	if target, ok = Classifier(config.Default(), "", "Claude Code", &stderr); !ok || target.Name != "decision-1" {
		t.Errorf("auto with an OpenRouter key: %+v", target)
	}
	if target, ok = Classifier(config.Default(), "jev", "Claude Code", &stderr); !ok || target.Name != "jev" {
		t.Errorf("explicit jev: %+v", target)
	}
	if _, ok = Classifier(config.Default(), "decision-1", "Claude Code", &stderr); !ok {
		t.Error("explicit decision-1 with an OpenRouter key should resolve")
	}
	if strings.Contains(stderr.String(), "secret") {
		t.Errorf("a key value leaked: %q", stderr.String())
	}
}

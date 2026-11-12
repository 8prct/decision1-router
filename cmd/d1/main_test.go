package main

import (
	"slices"
	"strings"
	"testing"
)

func TestSplitGlobal(t *testing.T) {
	cases := []struct {
		args           []string
		wantClassifier string
		wantRest       []string
		wantErr        string
	}{
		{[]string{"--classifier", "jev", "claude", "-p", "x"}, "jev", []string{"claude", "-p", "x"}, ""},
		{[]string{"--classifier=decision-1", "codex"}, "decision-1", []string{"codex"}, ""},
		{[]string{"claude", "--classifier", "x"}, "", []string{"claude", "--classifier", "x"}, ""},
		{[]string{"route", "hello"}, "", []string{"route", "hello"}, ""},
		{nil, "", nil, ""},
		{[]string{"--classifier"}, "", nil, "--classifier needs a value"},
		{[]string{"--classifier=", "claude"}, "", nil, "--classifier needs a value"},
		{[]string{"--classifier", "jevv", "claude"}, "", nil, "auto, decision-1, jev"},
	}
	for _, c := range cases {
		classifier, rest, err := splitGlobal(c.args)
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("%q: want an error containing %q, got %v", c.args, c.wantErr, err)
			}
			continue
		}
		if err != nil || classifier != c.wantClassifier || !slices.Equal(rest, c.wantRest) {
			t.Errorf("%q: got %q %q %v", c.args, classifier, rest, err)
		}
	}
}

func TestRunRejectsBadClassifierBeforeAnythingStarts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("D1_CLASSIFIER", "jevv")
	for _, args := range [][]string{{"route", "x"}, {"claude", "--version"}, {"codex", "--version"}} {
		if code := run(args); code != 2 {
			t.Errorf("run(%q) with D1_CLASSIFIER=jevv = %d, want 2", args, code)
		}
	}
	t.Setenv("D1_CLASSIFIER", "")
	if code := run([]string{"--classifier", "jevv", "claude", "--version"}); code != 2 {
		t.Errorf("a mistyped --classifier should exit 2, got %d", code)
	}
	if code := run([]string{"route", "--classifier", "jevv", "x"}); code != 2 {
		t.Errorf("a mistyped route --classifier should exit 2, got %d", code)
	}
}

func TestRouteWithoutKeysNamesWhatIsMissing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, name := range []string{"OPENROUTER_API_KEY", "JEV_API_KEY", "TYPESAFE_API_KEY", "D1_CLASSIFIER", "D1_CONFIG"} {
		t.Setenv(name, "")
	}
	if code := run([]string{"--classifier", "jev", "route", "x"}); code != 1 {
		t.Errorf("exit = %d, want 1 when the chosen classifier has no key", code)
	}
}

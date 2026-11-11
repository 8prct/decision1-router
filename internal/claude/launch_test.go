package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func envMap(env []string) map[string]string {
	out := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}

func TestEnvSetsLaunchVariables(t *testing.T) {
	env := Env(4321, []string{"PATH=/bin", "ANTHROPIC_BASE_URL=https://old.example", "HOME=/h"})
	got := envMap(env)
	want := map[string]string{
		"PATH":               "/bin",
		"HOME":               "/h",
		"ANTHROPIC_BASE_URL": "http://127.0.0.1:4321",
		"CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY":           "1",
		"ANTHROPIC_CUSTOM_MODEL_OPTION":                        "d1-router",
		"ANTHROPIC_CUSTOM_MODEL_OPTION_NAME":                   "D1 Router",
		"ANTHROPIC_CUSTOM_MODEL_OPTION_DESCRIPTION":            "Route each turn to the cheapest model that can do it",
		"ANTHROPIC_CUSTOM_MODEL_OPTION_SUPPORTED_CAPABILITIES": "thinking,adaptive_thinking,interleaved_thinking,effort,max_effort",
		"CLAUDE_CODE_DISABLE_UNKNOWN_MODEL_WINDOW_ENFORCEMENT": "1",
		"ANTHROPIC_MODEL": "d1-router",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	count := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, "ANTHROPIC_BASE_URL=") {
			count++
		}
	}
	if count != 1 {
		t.Errorf("ANTHROPIC_BASE_URL appears %d times", count)
	}
}

func TestEnvKeepsUserModel(t *testing.T) {
	got := envMap(Env(1, []string{"ANTHROPIC_MODEL=claude-opus-5-5"}))
	if got["ANTHROPIC_MODEL"] != "claude-opus-5-5" {
		t.Errorf("ANTHROPIC_MODEL = %q; a model the user set must win", got["ANTHROPIC_MODEL"])
	}
	got = envMap(Env(1, []string{"ANTHROPIC_MODEL="}))
	if got["ANTHROPIC_MODEL"] != "d1-router" {
		t.Errorf("an empty ANTHROPIC_MODEL should be replaced, got %q", got["ANTHROPIC_MODEL"])
	}
}

func writeSettings(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadSavedModel(t *testing.T) {
	if m, ok := ReadSavedModel(writeSettings(t, `{"model":"claude-opus-5-5"}`)); m != "claude-opus-5-5" || !ok {
		t.Errorf("got %q %v", m, ok)
	}
	if m, ok := ReadSavedModel(writeSettings(t, `{"model":"d1-router"}`)); m != "" || ok {
		t.Errorf("a leftover sentinel is not a preference worth restoring: %q %v", m, ok)
	}
	if _, ok := ReadSavedModel(writeSettings(t, `{"theme":"dark"}`)); ok {
		t.Error("no model key")
	}
	if _, ok := ReadSavedModel(filepath.Join(t.TempDir(), "absent.json")); ok {
		t.Error("missing file")
	}
	if _, ok := ReadSavedModel(writeSettings(t, `{broken`)); ok {
		t.Error("malformed file")
	}
}

func TestRestoreReplacesOnlyModelValue(t *testing.T) {
	original := "{\n\t\"zeta\" : 1,\n    \"model\"  :  \"d1-router\",\n  \"nested\": {\"model\": \"keep\", \"a\": [1,2 ,3]},\n\"env\":{\"X\":\"<y>&\"}\n}\n"
	path := writeSettings(t, original)
	if !RestoreSavedModel(path, "claude-opus-5-5", true) {
		t.Fatal("restore reported no change")
	}
	got, _ := os.ReadFile(path)
	want := strings.Replace(original, `"d1-router"`, `"claude-opus-5-5"`, 1)
	if string(got) != want {
		t.Errorf("file changed beyond the model value:\n got %q\nwant %q", got, want)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o644 {
		t.Errorf("file mode changed to %o", info.Mode().Perm())
	}
}

func TestRestoreRemovesKeyWhenNoPrevious(t *testing.T) {
	path := writeSettings(t, `{"zeta": 1, "model": "d1-router", "statusLine": {"type": "command", "command": "a < b"}, "big": 12345678901234567890}`)
	if !RestoreSavedModel(path, "", false) {
		t.Fatal("restore reported no change")
	}
	raw, _ := os.ReadFile(path)
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("result is not valid JSON: %v\n%s", err, raw)
	}
	if _, ok := got["model"]; ok {
		t.Error("model key should be gone")
	}
	if string(got["zeta"]) != "1" || string(got["big"]) != "12345678901234567890" {
		t.Errorf("values changed: %s", raw)
	}
	if !strings.Contains(string(raw), `"a < b"`) {
		t.Errorf("string was escaped or altered: %s", raw)
	}
	zeta, status := strings.Index(string(raw), `"zeta"`), strings.Index(string(raw), `"statusLine"`)
	if zeta < 0 || status < zeta {
		t.Errorf("key order changed: %s", raw)
	}
}

func TestRestoreLeavesRealModelAlone(t *testing.T) {
	for _, body := range []string{`{"model":"claude-sonnet-5-5"}`, `{"theme":"dark"}`, `{broken`, `{"nested":{"model":"d1-router"}}`} {
		path := writeSettings(t, body)
		if RestoreSavedModel(path, "claude-opus-5-5", true) {
			t.Errorf("restore changed %s", body)
		}
		if got, _ := os.ReadFile(path); string(got) != body {
			t.Errorf("file changed: %s -> %s", body, got)
		}
	}
	if RestoreSavedModel(filepath.Join(t.TempDir(), "absent.json"), "x", true) {
		t.Error("missing file")
	}
}

func TestUserStatusLine(t *testing.T) {
	project, home := t.TempDir(), t.TempDir()
	if got := UserStatusLine(project, home); got != "" {
		t.Errorf("no settings: %q", got)
	}
	os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"statusLine":{"type":"command","command":"home-cmd"}}`), 0o644)
	if got := UserStatusLine(project, home); got != "home-cmd" {
		t.Errorf("got %q", got)
	}
	os.WriteFile(filepath.Join(project, "settings.json"), []byte(`{"statusLine":{"type":"command","command":"project-cmd"}}`), 0o644)
	if got := UserStatusLine(project, home); got != "project-cmd" {
		t.Errorf("project settings should win, got %q", got)
	}
}

func TestStatusLineArgs(t *testing.T) {
	dir := t.TempDir()
	args := StatusLineArgs(dir, "/opt/my tools/d1")
	if len(args) != 2 || args[0] != "--settings" {
		t.Fatalf("args = %v", args)
	}
	raw, err := os.ReadFile(args[1])
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		StatusLine struct{ Type, Command string }
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.StatusLine.Type != "command" || settings.StatusLine.Command != `"/opt/my tools/d1" statusline` {
		t.Errorf("statusLine = %+v", settings.StatusLine)
	}
	t.Setenv("D1_NO_STATUSLINE", "1")
	if got := StatusLineArgs(dir, "/bin/d1"); !slices.Equal(got, nil) {
		t.Errorf("D1_NO_STATUSLINE should disable it, got %v", got)
	}
}

// Claude Code runs whatever the settings file says, so it must never be written into a
// directory someone else could have swapped in.
func TestStatusLineArgsRefusesSymlinkedDir(t *testing.T) {
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if got := StatusLineArgs(link, "/bin/d1"); got != nil {
		t.Errorf("args = %v, want nil", got)
	}
	if _, err := os.Stat(filepath.Join(target, "claude-settings.json")); !os.IsNotExist(err) {
		t.Error("settings were written through the symlink")
	}
}

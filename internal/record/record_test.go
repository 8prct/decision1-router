package record

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// isolate points the package at temp directories and restores the defaults afterwards.
func isolate(t *testing.T) {
	t.Helper()
	oldDir, oldLog, oldPrompts, oldMax, oldPruned := StatusDir, LogPath, LogPrompts, MaxLogBytes, pruned
	root := t.TempDir()
	StatusDir = filepath.Join(root, "status")
	LogPath = filepath.Join(root, "state", "decisions.jsonl")
	LogPrompts, pruned = true, false
	t.Cleanup(func() {
		StatusDir, LogPath, LogPrompts, MaxLogBytes, pruned = oldDir, oldLog, oldPrompts, oldMax, oldPruned
	})
}

func ptr(v float64) *float64 { return &v }

func sample(i int) Decision {
	return Decision{
		At: time.Unix(1_800_000_000+int64(i), 0).UTC(), CLI: "claude", Session: "s1",
		Prompt: fmt.Sprintf("prompt %d", i), Tier: "balanced", Model: "claude-sonnet-5-5",
		Reason: "classifier", Recommended: "balanced", Confidence: ptr(0.82),
		TaskComplexity: ptr(0.5), ContextTokens: 1200, CurrentTier: "strong", LatencyMS: 140, Cost: 0.00002,
	}
}

func logLines(t *testing.T) []string {
	t.Helper()
	f, err := os.Open(LogPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines
}

func TestStatusRoundTrip(t *testing.T) {
	isolate(t)
	WriteDecision("s1", sample(1))
	s := ReadStatus("s1")
	if s == nil || s.Manual || s.Tier != "balanced" || s.Model != "claude-sonnet-5-5" ||
		s.Confidence == nil || *s.Confidence != 0.82 || s.Prompt != "prompt 1" || !s.At.Equal(sample(1).At) {
		t.Fatalf("status = %+v", s)
	}
	if len(s.History) != 1 || s.History[0].Prompt != "prompt 1" {
		t.Errorf("history = %+v", s.History)
	}
	if ReadStatus("unknown") != nil {
		t.Error("unknown session should have no status")
	}
}

func TestHistoryCappedAtTwenty(t *testing.T) {
	isolate(t)
	for i := 0; i < 25; i++ {
		WriteDecision("s1", sample(i))
	}
	s := ReadStatus("s1")
	if len(s.History) != 20 || s.History[0].Prompt != "prompt 5" || s.History[19].Prompt != "prompt 24" {
		t.Errorf("history len %d, first %q, last %q", len(s.History), s.History[0].Prompt, s.History[19].Prompt)
	}
}

func TestManualStatus(t *testing.T) {
	isolate(t)
	WriteDecision("s1", sample(1))
	WriteManual("s1")
	if s := ReadStatus("s1"); s == nil || !s.Manual {
		t.Fatalf("status = %+v", s)
	}
	if len(logLines(t)) != 1 {
		t.Error("a manual marker must not be logged as a decision")
	}
}

func TestSessionIDIsSanitised(t *testing.T) {
	isolate(t)
	WriteDecision("../../etc/pass wd", sample(1))
	entries, _ := os.ReadDir(StatusDir)
	if len(entries) != 1 || entries[0].Name() != "etcpasswd.json" {
		t.Fatalf("entries = %v", entries)
	}
	if ReadStatus("../../etc/pass wd") == nil {
		t.Error("the same raw id should read back")
	}
}

func TestEmptySessionSkipsStatusButLogs(t *testing.T) {
	isolate(t)
	WriteDecision("", sample(1))
	if entries, _ := os.ReadDir(StatusDir); len(entries) != 0 {
		t.Errorf("entries = %v", entries)
	}
	if len(logLines(t)) != 1 {
		t.Error("decision should still be logged")
	}
}

func TestPermissions(t *testing.T) {
	isolate(t)
	WriteDecision("s1", sample(1))
	for path, want := range map[string]os.FileMode{
		StatusDir:                           0o700,
		filepath.Join(StatusDir, "s1.json"): 0o600,
		LogPath:                             0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", path, got, want)
		}
	}
}

func TestStaleStatusPrunedOnFirstWrite(t *testing.T) {
	isolate(t)
	os.MkdirAll(StatusDir, 0o700)
	old, recent := filepath.Join(StatusDir, "old.json"), filepath.Join(StatusDir, "recent.json")
	os.WriteFile(old, []byte("{}"), 0o600)
	os.WriteFile(recent, []byte("{}"), 0o600)
	eightDaysAgo := time.Now().Add(-8 * 24 * time.Hour)
	os.Chtimes(old, eightDaysAgo, eightDaysAgo)
	WriteDecision("s1", sample(1))
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("stale status file should be pruned")
	}
	if _, err := os.Stat(recent); err != nil {
		t.Error("recent status file should survive")
	}
}

func TestLogAppendsOneLinePerDecision(t *testing.T) {
	isolate(t)
	WriteDecision("s1", sample(1))
	WriteDecision("s2", sample(2))
	if n := len(logLines(t)); n != 2 {
		t.Fatalf("lines = %d", n)
	}
	got, err := ReadLog(time.Time{})
	if err != nil || len(got) != 2 || got[1].Prompt != "prompt 2" || got[0].Tier != "balanced" {
		t.Fatalf("ReadLog = %+v, %v", got, err)
	}
	since, _ := ReadLog(sample(2).At)
	if len(since) != 1 || since[0].Prompt != "prompt 2" {
		t.Errorf("since filter = %+v", since)
	}
}

func TestReadLogMissingFileIsEmpty(t *testing.T) {
	isolate(t)
	got, err := ReadLog(time.Time{})
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestReadLogSkipsCorruptLines(t *testing.T) {
	isolate(t)
	WriteDecision("s1", sample(1))
	f, _ := os.OpenFile(LogPath, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("{not json\n")
	f.Close()
	WriteDecision("s1", sample(2))
	got, err := ReadLog(time.Time{})
	if err != nil || len(got) != 2 {
		t.Fatalf("got %d, %v", len(got), err)
	}
}

func TestLogTruncatesPrompt(t *testing.T) {
	isolate(t)
	d := sample(1)
	d.Prompt = strings.Repeat("日", 300)
	WriteDecision("s1", d)
	got, _ := ReadLog(time.Time{})
	if n := len([]rune(got[0].Prompt)); n != 200 {
		t.Errorf("logged prompt has %d runes, want 200", n)
	}
	if n := len([]rune(ReadStatus("s1").Prompt)); n != 300 {
		t.Errorf("status prompt has %d runes, want the full 300", n)
	}
}

func TestLogOmitsPromptWhenDisabled(t *testing.T) {
	isolate(t)
	LogPrompts = false
	WriteDecision("s1", sample(1))
	if lines := logLines(t); strings.Contains(lines[0], "prompt 1") {
		t.Errorf("prompt leaked into the log: %s", lines[0])
	}
}

func TestLogRotates(t *testing.T) {
	isolate(t)
	MaxLogBytes = 300
	for i := 0; i < 6; i++ {
		WriteDecision("s1", sample(i))
	}
	if _, err := os.Stat(LogPath + ".1"); err != nil {
		t.Fatal("expected a rotated log file")
	}
	info, _ := os.Stat(LogPath)
	if info.Size() > 600 {
		t.Errorf("live log is %d bytes after rotation", info.Size())
	}
	if got, _ := ReadLog(time.Time{}); len(got) < 2 || got[len(got)-1].Prompt != "prompt 5" {
		t.Errorf("ReadLog should span the rotated file, got %d entries", len(got))
	}
}

func TestWriteDecisionSurvivesUnwritablePaths(t *testing.T) {
	isolate(t)
	blocker := filepath.Join(t.TempDir(), "file")
	os.WriteFile(blocker, nil, 0o600)
	StatusDir = filepath.Join(blocker, "status")
	LogPath = filepath.Join(blocker, "state", "decisions.jsonl")
	WriteDecision("s1", sample(1))
	WriteManual("s1")
	if ReadStatus("s1") != nil {
		t.Error("nothing should have been written")
	}
}

func TestStatusDirDefaultsToHome(t *testing.T) {
	home, _ := os.UserHomeDir()
	if !strings.HasPrefix(StatusDir, home+string(filepath.Separator)) {
		t.Errorf("StatusDir = %s, want a directory under %s", StatusDir, home)
	}
}

// A status directory that is a symlink, as another user could plant in a shared /tmp, must
// not be written through or pruned.
func TestSymlinkedStatusDirIsRefused(t *testing.T) {
	isolate(t)
	target := t.TempDir()
	os.Chmod(target, 0o755)
	stale := filepath.Join(target, "victim.json")
	os.WriteFile(stale, []byte("{}"), 0o644)
	longAgo := time.Now().Add(-30 * 24 * time.Hour)
	os.Chtimes(stale, longAgo, longAgo)
	StatusDir = filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, StatusDir); err != nil {
		t.Fatal(err)
	}

	WriteDecision("s1", sample(1))
	if _, err := os.Stat(filepath.Join(target, "s1.json")); !os.IsNotExist(err) {
		t.Error("status was written through the symlink")
	}
	if _, err := os.Stat(stale); err != nil {
		t.Error("a file behind the symlink was pruned")
	}
	if info, _ := os.Stat(target); info.Mode().Perm() == 0o700 {
		t.Error("the symlink target was chmodded")
	}
}

func TestLatestSession(t *testing.T) {
	isolate(t)
	if LatestSession() != "" {
		t.Error("no sessions yet")
	}
	WriteDecision("first", sample(1))
	WriteDecision("second", sample(2))
	past := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(StatusDir, "second.json"), past, past)
	if got := LatestSession(); got != "first" {
		t.Errorf("latest = %q", got)
	}
}

func TestDebugfOnlyWritesWhenEnabled(t *testing.T) {
	isolate(t)
	t.Setenv("D1_DEBUG", "")
	Debugf("hidden %d", 1)
	if _, err := os.Stat(DebugPath()); !os.IsNotExist(err) {
		t.Fatal("debug log written without D1_DEBUG")
	}
	t.Setenv("D1_DEBUG", "1")
	Debugf("shown %d", 2)
	data, err := os.ReadFile(DebugPath())
	if err != nil || !strings.Contains(string(data), "shown 2") {
		t.Fatalf("debug log = %q, %v", data, err)
	}
	if info, _ := os.Stat(DebugPath()); info.Mode().Perm() != 0o600 {
		t.Errorf("debug log mode = %o", info.Mode().Perm())
	}
}

func TestConcurrentWritesKeepEveryDecision(t *testing.T) {
	isolate(t)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			WriteDecision("s1", sample(i))
			ReadStatus("s1")
		}(i)
	}
	wg.Wait()
	s := ReadStatus("s1")
	if s == nil || len(s.History) != 16 {
		t.Fatalf("history = %d entries, want all 16; concurrent requests must not lose decisions", len(s.History))
	}
	if n := len(logLines(t)); n != 16 {
		t.Errorf("log lines = %d", n)
	}
	entries, _ := os.ReadDir(StatusDir)
	if len(entries) != 1 {
		t.Errorf("leftover temp files: %v", entries)
	}
}

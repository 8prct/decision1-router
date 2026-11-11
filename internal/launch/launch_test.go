package launch

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestSpawnReturnsExitCodeAndCleansUpOnce(t *testing.T) {
	cleanups := 0
	code := Spawn("/bin/sh", []string{"-c", "exit 3"}, os.Environ(), func() { cleanups++ })
	if code != 3 || cleanups != 1 {
		t.Errorf("code = %d, cleanups = %d", code, cleanups)
	}
}

func TestSpawnPassesArgsAndEnv(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	code := Spawn("/bin/sh", []string{"-c", `printf '%s %s' "$1" "$D1_TEST" > "$0"`, out, "an arg"},
		append(os.Environ(), "D1_TEST=from-env"), func() {})
	got, _ := os.ReadFile(out)
	if code != 0 || string(got) != "an arg from-env" {
		t.Errorf("code = %d, output = %q", code, got)
	}
}

func TestSpawnMissingBinary(t *testing.T) {
	cleanups := 0
	if code := Spawn("/nonexistent/binary", nil, nil, func() { cleanups++ }); code != 1 || cleanups != 1 {
		t.Errorf("code = %d, cleanups = %d", code, cleanups)
	}
}

func TestSpawnCleansUpWhenTerminated(t *testing.T) {
	cleaned := make(chan struct{})
	done := make(chan int, 1)
	go func() {
		done <- Spawn("/bin/sh", []string{"-c", "sleep 30"}, os.Environ(), func() { close(cleaned) })
	}()
	time.Sleep(300 * time.Millisecond)
	// SIGHUP is what a closed terminal sends; the launcher must still run its cleanup.
	syscall.Kill(os.Getpid(), syscall.SIGHUP)
	select {
	case <-cleaned:
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup did not run after SIGHUP")
	}
	if code := <-done; code != 1 {
		t.Errorf("code = %d, want 1 for a signalled child", code)
	}
}

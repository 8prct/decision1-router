// Package launch runs the real CLI as a child process that owns the terminal.
package launch

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
)

// Spawn runs the CLI with inherited stdio and returns its exit code (1 if it was killed by
// a signal or could not start). cleanup runs exactly once, whether the child exits on its
// own or the launcher is told to stop.
func Spawn(path string, args, env []string, cleanup func()) int {
	var once sync.Once
	done := func() { once.Do(cleanup) }
	defer done()

	cmd := exec.Command(path, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = env

	// Ctrl-C goes to the whole foreground process group, so the child already receives it
	// and decides what it means; the launcher must simply survive it. SIGTERM and SIGHUP
	// (a closed terminal) are passed on so the child shuts down and cleanup still runs.
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)

	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "[d1] could not start %s: %v\n", path, err)
		return 1
	}
	finished := make(chan struct{})
	go func() {
		for {
			select {
			case sig := <-signals:
				if sig != syscall.SIGINT {
					cmd.Process.Signal(sig)
				}
			case <-finished:
				return
			}
		}
	}()
	err := cmd.Wait()
	close(finished)

	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return exit.ExitCode()
	default:
		return 1
	}
}

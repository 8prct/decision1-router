package record

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// LogPath is the append-only decision log that `d1 stats` reads.
var LogPath = defaultLogPath()

// LogPrompts controls whether the start of each prompt is stored in the log.
var LogPrompts = true

// MaxLogBytes is the size past which the log is rotated to LogPath + ".1".
var MaxLogBytes int64 = 10 << 20

const loggedPromptRunes = 200

var logMu sync.Mutex

func defaultLogPath() string { return filepath.Join(stateDir(), "decisions.jsonl") }

// stateDir is where d1 keeps everything it writes at runtime.
func stateDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "d1-router")
}

func appendLog(d Decision) {
	if !LogPrompts {
		d.Prompt = ""
	} else if runes := []rune(d.Prompt); len(runes) > loggedPromptRunes {
		d.Prompt = string(runes[:loggedPromptRunes])
	}
	line, err := json.Marshal(d)
	if err != nil {
		return
	}
	logMu.Lock()
	defer logMu.Unlock()
	if os.MkdirAll(filepath.Dir(LogPath), dirMode) != nil {
		return
	}
	if info, err := os.Stat(LogPath); err == nil && info.Size() > MaxLogBytes {
		os.Rename(LogPath, LogPath+".1")
	}
	f, err := os.OpenFile(LogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, fileMode)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(append(line, '\n'))
}

// ReadLog returns logged decisions at or after since, oldest first, including the rotated
// file. Lines that do not parse are skipped.
func ReadLog(since time.Time) ([]Decision, error) {
	var out []Decision
	for _, path := range []string{LogPath + ".1", LogPath} {
		f, err := os.Open(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var d Decision
			if json.Unmarshal(sc.Bytes(), &d) != nil || d.At.Before(since) {
				continue
			}
			out = append(out, d)
		}
		f.Close()
	}
	return out, nil
}

// DebugEnabled reports whether D1_DEBUG is set.
func DebugEnabled() bool { return os.Getenv("D1_DEBUG") != "" }

// ModelsPath is where the model lists each CLI's account offers are kept between runs.
func ModelsPath() string { return filepath.Join(filepath.Dir(LogPath), "models.json") }

// DebugPath is where debug lines go. It sits beside the decision log and is owner-only.
func DebugPath() string { return filepath.Join(filepath.Dir(LogPath), "debug.log") }

// Debugf appends a timestamped line to the debug log when D1_DEBUG is set. It never writes
// to the terminal, which belongs to the CLI being wrapped.
func Debugf(format string, args ...any) {
	if !DebugEnabled() {
		return
	}
	logMu.Lock()
	defer logMu.Unlock()
	if os.MkdirAll(filepath.Dir(LogPath), dirMode) != nil {
		return
	}
	f, err := os.OpenFile(DebugPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, fileMode)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
}

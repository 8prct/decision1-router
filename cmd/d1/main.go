// Command d1 launches Claude Code or Codex behind a proxy that routes each turn by difficulty.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/8prct/decision1-router/internal/claude"
	"github.com/8prct/decision1-router/internal/codex"
	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/record"
)

const usage = `d1 - route each coding-CLI turn to the cheapest model that can do it

Usage:
  d1 claude [args...]     launch Claude Code with routing
  d1 codex [args...]      launch Codex with routing
  d1 route "<prompt>"     show how a prompt would be routed, without launching anything
  d1 explain [session]    explain the latest routing decision
  d1 stats [--since 7d]   summarise logged routing decisions
  d1 config init|path     create or locate the config file
`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	switch args[0] {
	case "config":
		return runConfig(args[1:])
	case "route":
		return runRoute(args[1:])
	case "claude":
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "d1: %v\n", err)
			return 1
		}
		return claude.Run(cfg, args[1:])
	case "codex":
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "d1: %v\n", err)
			return 1
		}
		return codex.Run(cfg, args[1:])
	case "explain":
		session := record.LatestSession()
		if len(args) > 1 {
			session = args[1]
		}
		fmt.Println(record.FormatExplanation(record.ReadStatus(session)))
		return 0
	case "stats":
		return runStats(args[1:])
	case "statusline":
		stdin, _ := io.ReadAll(os.Stdin)
		fmt.Println(record.RenderStatusLine(stdin, os.Getenv("D1_CHAIN_STATUSLINE")))
		return 0
	case "help", "-h", "--help":
		fmt.Print(usage)
		return 0
	}
	fmt.Fprintf(os.Stderr, "d1: unknown command %q\n\n%s", args[0], usage)
	return 2
}

func runConfig(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: d1 config init|path")
		return 2
	}
	path := config.Path()
	switch args[0] {
	case "path":
		fmt.Println(path)
		return 0
	case "init":
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			fmt.Fprintf(os.Stderr, "d1: %v\n", err)
			return 1
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			if os.IsExist(err) {
				fmt.Fprintf(os.Stderr, "d1: %s already exists; not overwriting\n", path)
			} else {
				fmt.Fprintf(os.Stderr, "d1: %v\n", err)
			}
			return 1
		}
		defer f.Close()
		if _, err := f.WriteString(config.DefaultTOML); err != nil {
			fmt.Fprintf(os.Stderr, "d1: %v\n", err)
			return 1
		}
		fmt.Println(path)
		return 0
	}
	fmt.Fprintln(os.Stderr, "usage: d1 config init|path")
	return 2
}

func runStats(args []string) int {
	fs := flag.NewFlagSet("stats", flag.ContinueOnError)
	since := fs.String("since", "", "only count decisions newer than this, e.g. 7d or 12h")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cutoff, err := record.ParseSince(*since, time.Now())
	if err != nil {
		fmt.Fprintf(os.Stderr, "d1: %v\n", err)
		return 2
	}
	decisions, err := record.ReadLog(cutoff)
	if err != nil {
		fmt.Fprintf(os.Stderr, "d1: %v\n", err)
		return 1
	}
	fmt.Println(record.FormatSummary(record.Summarize(decisions)))
	return 0
}

package codex

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/8prct/decision1-router/internal/config"
	"github.com/8prct/decision1-router/internal/decision"
	"github.com/8prct/decision1-router/internal/launch"
	"github.com/8prct/decision1-router/internal/record"
	"github.com/8prct/decision1-router/internal/route"
)

const provider = "d1"

// Args returns the Codex command line: a model provider that points at the proxy, and the
// routing sentinel as the model unless the user chose one themselves.
func Args(baseURL string, args []string) []string {
	userModel := false
	for _, arg := range args {
		if arg == "--model" || arg == "-m" || strings.HasPrefix(arg, "--model=") {
			userModel = true
		}
	}
	var out []string
	if !userModel {
		out = append(out, "--model", Sentinel)
	}
	for _, override := range []string{
		fmt.Sprintf(`model_provider=%q`, provider),
		fmt.Sprintf(`model_providers.%s.name="D1 Router"`, provider),
		fmt.Sprintf(`model_providers.%s.base_url=%q`, provider, baseURL),
		fmt.Sprintf(`model_providers.%s.wire_api="responses"`, provider),
		fmt.Sprintf(`model_providers.%s.requires_openai_auth=true`, provider),
		fmt.Sprintf(`model_providers.%s.supports_websockets=false`, provider),
	} {
		out = append(out, "--config", override)
	}
	return append(out, args...)
}

// Run launches Codex behind the routing proxy and returns its exit code.
func Run(cfg *config.Config, args []string) int {
	path, err := exec.LookPath("codex")
	if err != nil {
		fmt.Fprintln(os.Stderr, "[d1] OpenAI Codex is not installed, or `codex` is not on your PATH.\n"+
			"[d1] d1 runs the real Codex CLI; install it first: https://developers.openai.com/codex/cli")
		return 1
	}
	key := config.LoadKeys().OpenRouter
	if key == "" {
		fmt.Fprintln(os.Stderr, "[d1] no OPENROUTER_API_KEY found - starting Codex without routing\n"+
			"[d1] put OPENROUTER_API_KEY=... in ~/.config/d1-router/env to enable routing")
		return launch.Spawn(path, args, os.Environ(), func() {})
	}

	record.LogPrompts = cfg.Log.LogPrompts
	statusID := fmt.Sprintf("codex-%d", os.Getpid())
	classifier := decision.New(cfg, legacyTarget(cfg, key))
	classifier.Warm()
	engine := &route.Engine{Cfg: cfg, Asker: classifier, Stderr: os.Stderr}
	port, closeProxy, err := StartProxy(cfg, engine, statusID, ChatGPTUpstream, APIUpstream)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[d1] could not start the routing proxy (%v) - starting Codex without routing\n", err)
		return launch.Spawn(path, args, os.Environ(), func() {})
	}
	if record.DebugEnabled() {
		fmt.Fprintf(os.Stderr, "[d1] routing decisions -> %s\n", record.DebugPath())
	}
	env := append(os.Environ(), "D1_CODEX_STATUS_ID="+statusID)
	return launch.Spawn(path, Args(fmt.Sprintf("http://127.0.0.1:%d", port), args), env, closeProxy)
}

// legacyTarget is the Decision-1 target for an OpenRouter key.
func legacyTarget(cfg *config.Config, key string) config.Target {
	target, _ := cfg.Resolve("decision-1", config.Keys{OpenRouter: key})
	return target
}

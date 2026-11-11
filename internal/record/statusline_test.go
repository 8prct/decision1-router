package record

import (
	"strings"
	"testing"
	"time"
)

const statusInput = `{"session_id":"s1","model":{"display_name":"Opus 5.5"},"workspace":{"current_dir":"/Users/me/proj"},"context_window":{"used_percentage":41.6}}`

func TestRenderStatusLineRouted(t *testing.T) {
	isolate(t)
	d := sample(1)
	d.Tier, d.Model, d.Reason = "strong", "claude-opus-5-5", "classifier"
	WriteDecision("s1", d)
	out := RenderStatusLine([]byte(statusInput), "")
	for _, want := range []string{"claude-opus-5-5", "p=0.82", "proj", "42% context"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q lacks %q", out, want)
		}
	}
	if strings.Contains(out, "classifier") {
		t.Errorf("the ordinary reason should not be shown: %q", out)
	}
	if strings.Contains(out, "\n") {
		t.Errorf("no chained command, so one line only: %q", out)
	}
}

func TestRenderStatusLineShowsHeldReason(t *testing.T) {
	isolate(t)
	d := sample(1)
	d.Reason = "low-confidence-capped/no-change"
	WriteDecision("s1", d)
	if out := RenderStatusLine([]byte(statusInput), ""); !strings.Contains(out, "(low-confidence-capped)") {
		t.Errorf("output %q should name why routing held back", out)
	}
	d.Reason = "override"
	WriteDecision("s1", d)
	if out := RenderStatusLine([]byte(statusInput), ""); strings.Contains(out, "(override") {
		t.Errorf("an override needs no explanation: %q", out)
	}
}

func TestRenderStatusLineManualAndWaiting(t *testing.T) {
	isolate(t)
	if out := RenderStatusLine([]byte(statusInput), ""); !strings.Contains(out, "d1: waiting for first prompt") {
		t.Errorf("output = %q", out)
	}
	WriteManual("s1")
	out := RenderStatusLine([]byte(statusInput), "")
	if !strings.Contains(out, "manual") || !strings.Contains(out, "Opus 5.5") {
		t.Errorf("output = %q", out)
	}
}

func TestRenderStatusLineMalformedInput(t *testing.T) {
	isolate(t)
	for _, in := range []string{"", "not json", `{"session_id":7}`, `[]`} {
		if out := RenderStatusLine([]byte(in), ""); !strings.Contains(out, "d1: waiting for first prompt") {
			t.Errorf("input %q gave %q", in, out)
		}
	}
}

func TestRenderStatusLineChains(t *testing.T) {
	isolate(t)
	WriteDecision("s1", sample(1))
	out := RenderStatusLine([]byte(statusInput), `sid=$(cat | sed 's/.*"session_id":"\([^"]*\)".*/\1/'); echo "ORCA $sid"`)
	if !strings.Contains(out, "claude-sonnet-5-5") || !strings.Contains(out, "ORCA s1") {
		t.Errorf("output = %q; want the d1 segment and the chained command's output, which must receive the same stdin", out)
	}
	if out := RenderStatusLine([]byte(statusInput), "exit 3"); !strings.Contains(out, "claude-sonnet-5-5") {
		t.Errorf("a failing chained command must not hide the d1 segment: %q", out)
	}
}

func TestRenderStatusLineAbandonsSlowChain(t *testing.T) {
	isolate(t)
	WriteDecision("s1", sample(1))
	started := time.Now()
	out := RenderStatusLine([]byte(statusInput), "sleep 10; echo LATE")
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Errorf("took %v; a slow chained command should be abandoned after 2s", elapsed)
	}
	if !strings.Contains(out, "claude-sonnet-5-5") || strings.Contains(out, "LATE") {
		t.Errorf("output = %q", out)
	}
}

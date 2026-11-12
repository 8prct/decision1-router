package codex

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/8prct/decision1-router/internal/rawjson"
	"github.com/8prct/decision1-router/internal/record"
)

// DecisionEvents builds the server-sent events for a short commentary message telling the
// user which model the turn was routed to. Codex's UI shows the picker row, not the model
// the proxy rewrote to, so this is the only place the decision is visible.
func DecisionEvents(d record.Decision) []byte {
	reason, _, _ := strings.Cut(d.Reason, "/")
	target := d.Model
	if d.Effort != "" {
		target += ", effort " + d.Effort
	}
	var text string
	switch {
	case strings.HasPrefix(reason, "classifier-unavailable"):
		text = fmt.Sprintf("[d1] classifier unavailable; using %s.", target)
	case d.Confidence != nil:
		text = fmt.Sprintf("[d1] routed this turn to %s (%s, confidence %.2f).", target, reason, *d.Confidence)
	default:
		text = fmt.Sprintf("[d1] routed this turn to %s (%s).", target, reason)
	}

	random := make([]byte, 8)
	rand.Read(random)
	id := "d1-" + hex.EncodeToString(random)
	item := func(content []any) map[string]any {
		return map[string]any{
			"type": "message", "role": "assistant", "id": id, "phase": "commentary", "content": content,
		}
	}
	events := []map[string]any{
		{"type": "response.output_item.added", "item": item([]any{})},
		{"type": "response.output_text.delta", "item_id": id, "delta": text},
		{"type": "response.output_item.done", "item": item([]any{map[string]string{"type": "output_text", "text": text}})},
	}
	var out bytes.Buffer
	for _, event := range events {
		fmt.Fprintf(&out, "event: %s\ndata: %s\n\n", event["type"], rawjson.Marshal(event))
	}
	return out.Bytes()
}

var sseLine = regexp.MustCompile(`(?m)^(?:event|data):`)

// InjectAfterFirstEvent wraps a response body so that, if it is a server-sent event stream,
// events are inserted right after its first event. Anything else passes through unchanged.
func InjectAfterFirstEvent(body io.ReadCloser, events []byte) io.ReadCloser {
	return &injector{body: body, events: events}
}

type injector struct {
	body    io.ReadCloser
	events  []byte
	pending []byte       // bytes read before the first event boundary was seen
	out     bytes.Buffer // bytes ready to hand to the reader
	decided bool         // the first event has been found, or the stream ended without one
	err     error        // deferred error from the underlying body
}

func (in *injector) Read(p []byte) (int, error) {
	for {
		if in.out.Len() > 0 {
			return in.out.Read(p)
		}
		if in.err != nil {
			return 0, in.err
		}
		if in.decided {
			return in.body.Read(p)
		}
		buf := make([]byte, 4096)
		n, err := in.body.Read(buf)
		in.pending = append(in.pending, buf[:n]...)
		if end := bytes.Index(in.pending, []byte("\n\n")); end >= 0 {
			first := in.pending[:end+2]
			in.out.Write(first)
			if sseLine.Match(first) {
				in.out.Write(in.events)
			}
			in.out.Write(in.pending[end+2:])
			in.pending, in.decided = nil, true
		}
		if err != nil {
			in.out.Write(in.pending)
			in.pending, in.decided, in.err = nil, true, err
		}
	}
}

func (in *injector) Close() error { return in.body.Close() }

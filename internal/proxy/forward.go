// Package proxy is the loopback HTTP forwarder shared by the Claude and Codex proxies. It
// buffers each request so a hook can rewrite it, then streams the upstream response back
// as it arrives.
package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Hooks struct {
	// Rewrite receives the whole request body and returns the body to send and the upstream
	// base URL. It may also edit r.Header, which is what gets forwarded.
	Rewrite func(r *http.Request, body []byte) (out []byte, upstream string)
	// Response, if set, may replace resp.Body and edit resp.Header before the response is
	// streamed to the client.
	Response func(r *http.Request, resp *http.Response)
}

type slotKey struct{}

// SetState stores a value for this request that State returns later, so a Rewrite hook can
// pass what it decided to the Response hook.
func SetState(r *http.Request, v any) {
	if slot, ok := r.Context().Value(slotKey{}).(*any); ok {
		*slot = v
	}
}

// State returns the value SetState stored for this request, or nil.
func State(r *http.Request) any {
	if slot, ok := r.Context().Value(slotKey{}).(*any); ok {
		return *slot
	}
	return nil
}

// Headers that describe one hop and must not be copied to the next.
var hopByHop = []string{
	"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
	"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

// Compression is left to the client: the proxy never asks for it on its own and never
// decodes it, so compressed responses pass through byte for byte.
var transport = &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DisableCompression:    true,
	ForceAttemptHTTP2:     true,
	MaxIdleConnsPerHost:   8,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: time.Second,
}

// Start listens on an ephemeral loopback port and returns it with a function that stops
// the proxy.
func Start(h Hooks) (port int, closeFn func(), err error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, nil, err
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serve(h, w, r)
	})}
	go server.Serve(listener)
	// server.Close only closes listeners that Serve has already registered. If the proxy is
	// closed before that goroutine gets going, the port would stay open, so the listener is
	// closed directly as well.
	return listener.Addr().(*net.TCPAddr).Port, func() {
		server.Close()
		listener.Close()
	}, nil
}

func serve(h Hooks, w http.ResponseWriter, r *http.Request) {
	// Claude Code probes the base URL before its first request.
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	// A per-request slot lets the Rewrite hook hand something to the Response hook.
	var slot any
	r = r.WithContext(context.WithValue(r.Context(), slotKey{}, &slot))
	out, upstream := h.Rewrite(r, body)
	target, err := url.Parse(upstream)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	target.Path = strings.TrimRight(target.Path, "/") + r.URL.Path
	target.RawPath = ""
	target.RawQuery = r.URL.RawQuery

	req, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), bytes.NewReader(out))
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	if len(out) == 0 {
		req.Body = http.NoBody
	}
	copyHeaders(req.Header, r.Header)
	req.ContentLength = int64(len(out))

	resp, err := transport.RoundTrip(req)
	if err != nil {
		if r.Context().Err() == nil {
			fail(w, http.StatusBadGateway, err)
		}
		return
	}
	if h.Response != nil {
		h.Response(r, resp)
	}
	defer resp.Body.Close()
	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	stream(r.Context(), w, resp.Body)
}

func copyHeaders(dst, src http.Header) {
	for name, values := range src {
		dst[name] = append([]string(nil), values...)
	}
	for _, name := range hopByHop {
		dst.Del(name)
	}
}

// stream copies the response as it arrives, flushing after every read so server-sent
// events reach the CLI without buffering delay.
func stream(ctx context.Context, w http.ResponseWriter, body io.Reader) {
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32<<10)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil || ctx.Err() != nil {
			return
		}
	}
}

func fail(w http.ResponseWriter, status int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{
		"type":  "error",
		"error": map[string]string{"type": "proxy_error", "message": err.Error()},
	})
}

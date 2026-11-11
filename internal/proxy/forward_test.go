package proxy

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func start(t *testing.T, h Hooks) string {
	t.Helper()
	port, closeProxy, err := Start(h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeProxy)
	return fmt.Sprintf("http://127.0.0.1:%d", port)
}

func to(upstream string) Hooks {
	return Hooks{Rewrite: func(r *http.Request, body []byte) ([]byte, string) { return body, upstream }}
}

func TestForwardsRequestAndResponse(t *testing.T) {
	var got *http.Request
	var gotBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(r.Context())
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("X-Upstream", "yes")
		w.WriteHeader(201)
		io.WriteString(w, "created")
	}))
	defer upstream.Close()
	base := start(t, to(upstream.URL+"/prefix/"))

	req, _ := http.NewRequest("POST", base+"/v1/messages?beta=true", strings.NewReader(`{"a":1}`))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != 201 || string(body) != "created" || resp.Header.Get("X-Upstream") != "yes" {
		t.Errorf("response = %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if got.URL.RequestURI() != "/prefix/v1/messages?beta=true" {
		t.Errorf("upstream path = %q", got.URL.RequestURI())
	}
	if got.Header.Get("Authorization") != "Bearer secret" || got.Header.Get("Anthropic-Version") != "2023-06-01" {
		t.Errorf("headers lost: %v", got.Header)
	}
	if got.Host != strings.TrimPrefix(upstream.URL, "http://") {
		t.Errorf("host = %q", got.Host)
	}
	if gotBody != `{"a":1}` || got.ContentLength != 7 {
		t.Errorf("body = %q, content-length %d", gotBody, got.ContentLength)
	}
}

func TestRewriteReplacesBody(t *testing.T) {
	var gotBody string
	var gotLen int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody, gotLen = string(b), r.ContentLength
	}))
	defer upstream.Close()
	base := start(t, Hooks{Rewrite: func(r *http.Request, body []byte) ([]byte, string) {
		return []byte(`{"rewritten":true}`), upstream.URL
	}})
	resp, err := http.Post(base+"/x", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotBody != `{"rewritten":true}` || gotLen != int64(len(gotBody)) {
		t.Errorf("body = %q, content-length %d", gotBody, gotLen)
	}
}

func TestDoesNotAddAcceptEncoding(t *testing.T) {
	var encoding string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		encoding = r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Encoding", "gzip")
		w.Write([]byte{0x1f, 0x8b, 0x08, 0x00})
	}))
	defer upstream.Close()
	base := start(t, to(upstream.URL))

	req, _ := http.NewRequest("GET", base+"/v1/models", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	tr := &http.Transport{DisableCompression: true}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if encoding != "gzip" {
		t.Errorf("client's Accept-Encoding should pass through, got %q", encoding)
	}
	if resp.Header.Get("Content-Encoding") != "gzip" || len(body) != 4 || body[0] != 0x1f {
		t.Errorf("compressed bytes must pass through untouched: %v %v", resp.Header, body)
	}

	req, _ = http.NewRequest("GET", base+"/v1/models", nil)
	resp, err = tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if encoding != "" {
		t.Errorf("proxy must not add Accept-Encoding on its own, got %q", encoding)
	}
}

func TestStreamsChunkByChunk(t *testing.T) {
	second := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: one\ndata: 1\n\n")
		w.(http.Flusher).Flush()
		<-second
		io.WriteString(w, "event: two\ndata: 2\n\n")
	}))
	defer upstream.Close()
	base := start(t, to(upstream.URL))

	resp, err := http.Post(base+"/v1/messages", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)
	first := make(chan string, 1)
	go func() {
		line, _ := reader.ReadString('\n')
		first <- line
	}()
	select {
	case line := <-first:
		if line != "event: one\n" {
			t.Errorf("first line = %q", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first event was not delivered before the upstream sent the second")
	}
	close(second)
	rest, _ := io.ReadAll(reader)
	if !strings.Contains(string(rest), "event: two") {
		t.Errorf("rest = %q", rest)
	}
}

func TestUpstreamDownReturns502(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := "http://" + l.Addr().String()
	l.Close()
	base := start(t, to(dead))
	resp, err := http.Post(base+"/v1/messages", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 502 || resp.Header.Get("Content-Type") != "application/json" ||
		!strings.Contains(string(body), `"error"`) {
		t.Errorf("got %d %q", resp.StatusCode, body)
	}
}

func TestHeadProbeAnsweredLocally(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer upstream.Close()
	base := start(t, to(upstream.URL))
	resp, err := http.Head(base + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || hits.Load() != 0 {
		t.Errorf("status %d, upstream hits %d", resp.StatusCode, hits.Load())
	}
}

func TestResponseHookCanReplaceBody(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "original")
	}))
	defer upstream.Close()
	h := to(upstream.URL)
	h.Response = func(r *http.Request, resp *http.Response) {
		resp.Body.Close()
		resp.Body = io.NopCloser(strings.NewReader("a much longer replacement"))
		resp.Header.Del("Content-Length")
	}
	base := start(t, h)
	resp, err := http.Get(base + "/models")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "a much longer replacement" {
		t.Errorf("body = %q", body)
	}
}

func TestListensOnLoopbackOnly(t *testing.T) {
	port, closeProxy, err := Start(to("http://127.0.0.1:1"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeProxy()
	if port <= 0 {
		t.Fatalf("port = %d", port)
	}
	closeProxy()
	if _, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
		t.Error("proxy should stop listening after close")
	}
}

func TestStatePassesFromRewriteToResponse(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer upstream.Close()
	got := make(chan any, 2)
	base := start(t, Hooks{
		Rewrite: func(r *http.Request, body []byte) ([]byte, string) {
			if r.URL.Path == "/tagged" {
				SetState(r, "decision")
			}
			return body, upstream.URL
		},
		Response: func(r *http.Request, resp *http.Response) { got <- State(r) },
	})
	for _, path := range []string{"/tagged", "/plain"} {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if first, second := <-got, <-got; first != "decision" || second != nil {
		t.Errorf("state = %v, %v; want it scoped to its own request", first, second)
	}
}

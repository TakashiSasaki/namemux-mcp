package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TakashiSasaki/namemux-mcp/internal/lookup"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testOrigin = "https://names.example.org"

func TestPublicSettings(t *testing.T) {
	for _, origin := range []string{"", "https://", "http://names.example.org", testOrigin + "/", testOrigin + "?x", testOrigin + ":9443", "https://localhost", "https://u@names.example.org", "https://127.0.0.1", "https://*.example.org", "https://x..org"} {
		if _, err := publicHandler(testServer(t), origin); err == nil {
			t.Fatalf("unexpected origin %q", origin)
		}
	}
	t.Setenv("LISTEN_PID", "")
	for _, extra := range [][]string{nil, {"-listen", "127.0.0.1:8000"}, {"-token-file", "missing"}} {
		if err := run(t.Context(), append([]string{"-public-origin", testOrigin}, extra...)); err == nil {
			t.Fatal("expected an inherited Unix socket")
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	f, err := l.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := unixListener(f); err == nil {
		t.Fatal("accepted TCP listener")
	}
}

func TestPublicMCP(t *testing.T) {
	h, err := publicHandler(testServer(t), testOrigin)
	if err != nil {
		t.Fatal(err)
	}
	const data = "{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/list\"}"
	for _, tc := range []struct {
		label  string
		want   int
		modify func(*http.Request)
	}{
		{"anonymous", 200, func(*http.Request) {}},
		{"browser", 200, func(r *http.Request) { r.Header.Set("Origin", testOrigin) }},
		{"case insensitive host", 200, func(r *http.Request) { r.Host = "Names.Example.Org:443" }},
		{"wrong host", 403, func(r *http.Request) { r.Host = "unrelated.example.org" }},
		{"foreign origin", 403, func(r *http.Request) { r.Header.Set("Origin", testOrigin+".evil") }},
		{"opaque", 403, func(r *http.Request) { r.Header.Set("Origin", "null") }},
		{"empty", 403, func(r *http.Request) { r.Header.Set("Origin", "") }},
		{"repeated origin", 403, func(r *http.Request) { r.Header["Origin"] = []string{testOrigin, testOrigin} }},
		{"cross-site", 403, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }},
		{"query", 404, func(r *http.Request) { r.URL.RawQuery = "extra=1" }},
		{"trailing question mark", 404, func(r *http.Request) { r.URL.ForceQuery = true }},
		{"encoded", 404, func(r *http.Request) { r.URL.RawPath = "/%6dcp" }},
		{"wrong path", 404, func(r *http.Request) { r.URL.Path = "/mcp/args" }},
		{"method", 405, func(r *http.Request) { r.Method = "GET" }},
		{"encoding", 415, func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") }},
		{"form", 415, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }},
		{"too big", 413, func(r *http.Request) { r.ContentLength = (64 << 10) + 1 }},
		{"too big streamed", 413, func(r *http.Request) {
			r.ContentLength = -1
			r.Body = io.NopCloser(strings.NewReader(strings.Repeat(" ", 64<<10) + data))
		}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/mcp", strings.NewReader(data))
			r.Host = "names.example.org"
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept", "application/json, text/event-stream")
			tc.modify(r)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatalf("%s got %d want %d, headers %v", tc.label, w.Code, tc.want, w.Header())
			}
			if tc.want == 200 && !strings.Contains(w.Body.String(), "onion_service_status") {
				t.Fatal("tool list missing")
			}
			if tc.want == 405 && w.Header().Get("Allow") != "POST" {
				t.Fatal("missing allow header")
			}
		})
	}
}

func TestAnonymousStreamableUnix(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("Unix sockets required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "service")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	f, err := listener.(*net.UnixListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	inherited, err := unixListener(f)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := publicHandler(testServerAt(t, testOrigin), testOrigin)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- serveHTTP(ctx, inherited, handler) }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	info := checkClient(t, ctx, &mcp.StreamableClientTransport{Endpoint: "http://names.example.org/mcp", HTTPClient: client, DisableStandaloneSSE: true, MaxRetries: -1})
	if info.WebsiteURL != testOrigin+"/" || len(info.Icons) != 2 {
		t.Fatalf("unexpected public serverInfo: %+v", info)
	}
	for i, path := range []string{"icons/icon-512.png", "favicon.svg"} {
		data, err := os.ReadFile(filepath.Join("web", path))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		want := fmt.Sprintf("%s/%s?v=%x", testOrigin, path, sum[:6])
		if got := info.Icons[i].Source; got != want {
			t.Errorf("MCP icon URL = %q, want %q", got, want)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPreviewOptIn(t *testing.T) {
	handler := testServer(t)
	svc, err := lookup.NewOnionServices(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	preview, err := svc.NewPreview(filepath.Join(t.TempDir(), "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	addPreview(handler, preview)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server, client := mcp.NewInMemoryTransports()
	ss, err := handler.Connect(ctx, server, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 6 {
		t.Fatal("preview missing")
	}
	r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "onion_preview", Arguments: map[string]string{"url": "https://example.org/"}})
	if err != nil || !r.IsError {
		t.Fatal("accepted a non-onion destination")
	}
}

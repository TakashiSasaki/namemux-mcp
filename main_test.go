package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TakashiSasaki/namemux-mcp/internal/lookup"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testServer(t *testing.T) *mcp.Server {
	t.Helper()
	return testServerAt(t, "")
}

func testServerAt(t *testing.T, origin string) *mcp.Server {
	t.Helper()
	svc, err := lookup.NewOnionServices(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	return newServer(svc, origin)
}

func checkClient(t *testing.T, ctx context.Context, transport mcp.Transport) *mcp.Implementation {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "namemux-test", Version: "1.0.0"}, nil)
	cs, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	info := cs.InitializeResult().ServerInfo
	if info.Name != "namemux" || info.Title != "NameMux DNS & Domain Registration" || info.Version != version {
		t.Fatalf("server info = %+v", info)
	}
	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
		a := tool.Annotations
		if tool.InputSchema == nil || tool.OutputSchema == nil || tool.Description == "" || a == nil || !a.ReadOnlyHint ||
			a.OpenWorldHint == nil || *a.OpenWorldHint != (tool.Name != "onion_validate") {
			t.Fatalf("missing schema or incorrect annotations for %s", tool.Name)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"dns_compare", "dns_lookup", "domain_registration", "onion_service_status", "onion_validate"}) {
		t.Fatalf("tools = %v", names)
	}
	resources, err := cs.ListResources(ctx, nil)
	if err != nil || len(resources.Resources) != 1 || resources.Resources[0].URI != guideURI {
		t.Fatalf("resource list: %v, %v", resources, err)
	}
	guideResult, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: guideURI})
	if err != nil || len(guideResult.Contents) != 1 || guideResult.Contents[0].MIMEType != "text/markdown" {
		t.Fatalf("guide: %v, %v", guideResult, err)
	}
	for _, name := range names {
		if !strings.Contains(guideResult.Contents[0].Text, name) {
			t.Errorf("guide missing %s", name)
		}
	}
	for _, tc := range []struct {
		name  string
		args  map[string]string
		field string
		want  any
	}{
		{"onion_service_status", map[string]string{}, "status", "disabled"},
		{"onion_validate", map[string]string{"address": "private.onion"}, "valid", false},
	} {
		out, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tc.name, Arguments: tc.args})
		if err != nil || out.IsError || len(out.Content) != 1 {
			t.Fatalf("tool %s: %v, %v", tc.name, out, err)
		}
		data, ok := out.StructuredContent.(map[string]any)
		if !ok || data[tc.field] != tc.want {
			t.Errorf("%s output = %+v", tc.name, out.StructuredContent)
		}
	}
	for _, name := range []string{"dns_lookup", "dns_compare", "domain_registration"} {
		out, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]string{"name": "private.onion"}})
		if err != nil || !out.IsError {
			t.Fatalf("expected a tool error from %s: %+v, %v", name, out, err)
		}
		raw, _ := json.Marshal(out)
		if strings.Contains(string(raw), "private.onion") {
			t.Errorf("%s echoed address", name)
		}
	}
	return info
}

func TestInMemoryMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	a, b := mcp.NewInMemoryTransports()
	ss, err := testServer(t).Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	checkClient(t, ctx, b)
}

type bearerTransport struct {
	http.RoundTripper
	token string
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r.Clone(r.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return b.RoundTripper.RoundTrip(req)
}

func TestStreamableMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	token := strings.Repeat("x", 40)
	s := httptest.NewUnstartedServer(nil)
	s.Config.Handler = localHandler(testServer(t), s.Listener.Addr().String(), token)
	s.Start()
	defer s.Close()
	web := s.Client()
	web.Transport = bearerTransport{web.Transport, token}
	checkClient(t, ctx, &mcp.StreamableClientTransport{Endpoint: s.URL + "/mcp", HTTPClient: web, DisableStandaloneSSE: true, MaxRetries: -1})
}

func TestLocalHTTPGuard(t *testing.T) {
	const addr = "127.0.0.1:8000"
	token := strings.Repeat("x", 40)
	auth := "Bearer " + token
	handler := localHandler(testServer(t), addr, token)
	for _, tc := range []struct {
		host, path, origin string
		headers            []string
		status             int
	}{
		{addr, "/mcp", "", nil, 401},
		{addr, "/mcp", "", []string{"Bearer wrong"}, 401},
		{addr, "/mcp", "", []string{auth, auth}, 401},
		{"external.example.org", "/mcp", "", []string{auth}, 403},
		{addr, "/mcp", "https://example.org", []string{auth}, 403},
		{addr, "/mcp", "null", []string{auth}, 403},
		{addr, "/other", "", []string{auth}, 404},
		{addr, "/mcp?key=test", "", []string{auth}, 404},
	} {
		r := httptest.NewRequest("POST", "http://"+tc.host+tc.path, nil)
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		for _, v := range tc.headers {
			r.Header.Add("Authorization", v)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), token) {
			t.Errorf("%s %s: status %d", tc.host, tc.path, w.Code)
		}
	}
}

func TestLocalSettings(t *testing.T) {
	for _, value := range []string{"127.0.0.1:8081", "[::1]:9999"} {
		if !localAddress(value) {
			t.Errorf("rejected %s", value)
		}
	}
	for _, value := range []string{"", ":443", "127.0.0.1:0", "localhost:8000", "192.0.2.1:80", "[::]:9000", "[::1%lo]:80"} {
		if localAddress(value) {
			t.Errorf("accepted %s", value)
		}
	}
	path := filepath.Join(t.TempDir(), "token")
	token := strings.Repeat("z", 32)
	for _, tc := range []struct {
		value string
		mode  os.FileMode
		ok    bool
	}{
		{token + "\n", 0600, true}, {token + "\r\n", 0400, true}, {token, 0644, false},
		{"short", 0600, false}, {token + " ", 0600, false}, {token + "\nmore", 0600, false},
		{strings.Repeat("z", 1025), 0600, false},
	} {
		f := filepath.Join(t.TempDir(), "secret")
		if err := os.WriteFile(f, []byte(tc.value), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(f, tc.mode); err != nil {
			t.Fatal(err)
		}
		got, err := readToken(f)
		if (err == nil) != tc.ok || (tc.ok && got != token) {
			t.Errorf("token check: mode %o length %d err %v", tc.mode, len(tc.value), err)
		}
	}
	if err := os.WriteFile(path, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	if _, err := readToken(path + ".link"); err == nil {
		t.Error("accepted symlink")
	}
	for _, args := range [][]string{{"-listen", "127.0.0.1:8000"}, {"-listen", "0.0.0.0:8080", "-token-file", path}, {"-token-file", path}, {"-onion", "bad"}, {"extra"}} {
		if err := run(t.Context(), args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestPublicMetadataOrigin(t *testing.T) {
	const base = "https://example.org/"
	for _, origin := range []string{"https://example.org", base} {
		info := serverIdentity(origin)
		if info.WebsiteURL != base || len(info.Icons) != 2 || !strings.HasPrefix(info.Icons[0].Source, base+"icons/icon-512.png") || !strings.HasPrefix(info.Icons[1].Source, base+"favicon.svg") {
			t.Fatalf("invalid public metadata: %+v", info)
		}
	}
	for _, bad := range []string{"", "http://example.org/", "https://name@example.org", "https://example.org/mcp", "https://example.org/?key=value"} {
		if info := serverIdentity(bad); len(info.Icons) > 0 || info.WebsiteURL != serverIdentity("").WebsiteURL {
			t.Fatalf("accepted invalid root %q", bad)
		}
	}
}

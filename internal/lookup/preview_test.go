package lookup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPreviewBoundaries(t *testing.T) {
	good := fixtureAddress(3, false)
	for _, v := range []struct{ url, port string }{
		{"https://" + good + "/a?q=test#hidden", "443"},
		{"http://" + strings.ToUpper(good) + ":80", "80"},
		{"https://" + good + ":443/", "443"},
		{"http://" + good + "./foo", "80"},
	} {
		u, d, err := previewURL(v.url)
		if err != nil || u.Host != good || u.Fragment != "" || d != good+":"+v.port {
			t.Fatal("a standard URL was not normalized")
		}
	}
	for _, v := range []string{
		"", good, "http://", "ftp://" + good, "https://example.org/", "http://127.0.0.1/", "http://[::1]/",
		"http://" + good + ":81", "http://" + good + ":443", "http://" + good + ":", "https://" + good + ":80",
		"http://user:pw@" + good, "https://" + good + "@example.org", "http://" + good + ".example.org",
		"http://x." + good, "http://" + fixtureAddress(2, false), "https://" + fixtureAddress(3, true),
		"https://" + good + "/\n", "https://" + good + "\\x", "https://" + good + "/" + strings.Repeat("x", 2048),
		"http://" + good + "/space here", "http://@" + good,
	} {
		if u, _, err := previewURL(v); err == nil || u != nil || strings.Contains(err.Error(), good) {
			t.Fatal("bad preview input accepted or disclosed")
		}
	}
	s, _ := NewOnionServices(nil, "")
	for _, v := range []string{"", "relative", "/", "/some/../sock"} {
		if _, err := s.NewPreview(v); err == nil {
			t.Fatalf("accepted renderer path %q", v)
		}
	}
}

type testTor struct {
	host     string
	response string
	requests atomic.Int32
	done     chan error
}

func (f *testTor) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if f.requests.Add(1) != 1 || addr != f.host+":80" || network != "tcp" {
		return nil, errors.New("unexpected destination")
	}
	a, b := net.Pipe()
	go func() {
		defer b.Close()
		b.SetDeadline(time.Now().Add(4 * time.Second))
		req, err := http.ReadRequest(bufio.NewReader(b))
		if err != nil {
			f.done <- err
			return
		}
		req.Body.Close()
		if req.Host != f.host || req.Method != "GET" || req.RequestURI != "/path?item=1" || req.Header.Get("Cookie")+req.Header.Get("Authorization")+req.Header.Get("Referer") != "" {
			f.done <- errors.New("unexpected HTTP request")
			return
		}
		f.done <- nil
		io.WriteString(b, f.response)
	}()
	return a, nil
}

func TestPreviewFetch(t *testing.T) {
	const doc = "<!doctype html><title>fixture</title><p>hello</p>"
	host := fixtureAddress(3, false)
	for _, tc := range []struct{ want, headers, body string }{
		{"rendered", "200 OK\r\nContent-Type: text/html; charset=utf-8", doc},
		{"redirect", "302 Found\r\nLocation: https://example.org/", doc},
		{"unsupported_content", "200 OK\r\nContent-Type: application/pdf", doc},
		{"unsupported_content", "200 OK\r\nContent-Type: text/html\r\nContent-Disposition: attachment", doc},
		{"unsupported_content", "200 OK\r\nContent-Type: text/html\r\nContent-Encoding: gzip", doc},
		{"too_large", "200 OK\r\nContent-Type: text/html", strings.Repeat("a", maxHTML+1)},
		{"read_failed", "200 OK\r\nContent-Type: text/html", ""},
	} {
		t.Run(tc.want, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "renderer")
			svc, _ := NewOnionServices(nil, "")
			p, err := svc.NewPreview(path)
			if err != nil {
				t.Fatal(err)
			}
			f := &testTor{host: host, done: make(chan error, 1), response: fmt.Sprintf("HTTP/1.1 %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", tc.headers, len(tc.body), tc.body)}
			p.tor = f
			if tc.want == "rendered" {
				if filepath.Separator != '/' {
					t.Skip("requires Unix socket")
				}
				ln, err := net.Listen("unix", path)
				if err != nil {
					t.Fatal(err)
				}
				defer ln.Close()
				var imageData bytes.Buffer
				if err := png.Encode(&imageData, image.NewGray(image.Rect(0, 0, 1200, 800))); err != nil {
					t.Fatal(err)
				}
				go func() {
					conn, err := ln.Accept()
					if err != nil {
						return
					}
					defer conn.Close()
					conn.SetDeadline(time.Now().Add(4 * time.Second))
					var size uint32
					if binary.Read(conn, binary.BigEndian, &size) != nil || size != uint32(len(doc)) {
						return
					}
					buf := make([]byte, size)
					if _, err = io.ReadFull(conn, buf); err == nil && string(buf) == doc {
						conn.Write(imageData.Bytes())
					}
				}()
			}
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			in := PreviewInput{"http://" + host + "/path?item=1#not-sent"}
			result, raw, err := p.Capture(ctx, in)
			if err != nil || result.Status != tc.want || result.Observed == "" || f.requests.Load() != 1 {
				t.Fatalf("got %+v err=%v", result, err)
			}
			if err := <-f.done; err != nil {
				t.Fatal(err)
			}
			if (result.Status == "rendered") != (len(raw) > 0) {
				t.Fatal("image status mismatch")
			}
			if len(raw) > 0 && (result.MIME != "image/png" || result.Width != 1200 || result.Height != 800) {
				t.Fatal("wrong dimensions")
			}
			encoded, _ := json.Marshal(result)
			for _, private := range []string{host, "example.org", "/path?item", "<title>"} {
				if bytes.Contains(encoded, []byte(private)) {
					t.Fatal("request, location or raw content in result")
				}
			}
			if _, _, err := p.Capture(ctx, in); err == nil || !strings.Contains(err.Error(), "rate limited") {
				t.Fatal("missing rate limit")
			}
			p.slot <- struct{}{}
			if _, _, err := p.Capture(ctx, in); err == nil || !strings.Contains(err.Error(), "busy") {
				t.Fatal("missing concurrency limit")
			}
		})
	}
}

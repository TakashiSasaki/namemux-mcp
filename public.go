package main

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Public mode never opens a TCP listener or finds a token on behalf of its caller.
// The service manager supplies one private Unix listener to the reverse proxy.
func publicListener() (net.Listener, error) {
	if os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) || os.Getenv("LISTEN_FDS") != "1" {
		return nil, errors.New("public mode requires one inherited Unix socket")
	}
	file := os.NewFile(3, "public-http")
	if file == nil {
		return nil, errors.New("missing listener")
	}
	defer file.Close()
	return unixListener(file)
}

func unixListener(file *os.File) (net.Listener, error) {
	l, err := net.FileListener(file)
	if err != nil {
		return nil, errors.New("invalid listener")
	}
	if l.Addr().Network() != "unix" {
		l.Close()
		return nil, errors.New("public mode requires a Unix stream socket")
	}
	return l, nil
}

var publicName = regexp.MustCompile("^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z]{2,63}$")

func publicHandler(s *mcp.Server, origin string) (http.Handler, error) {
	u, err := url.Parse(origin)
	if err != nil || len(u.Host) > 253 || origin != "https://"+u.Host || !publicName.MatchString(u.Host) {
		return nil, errors.New("expected an HTTPS origin with a lower-case DNS hostname and no port or path")
	}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{
			Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 64 << 10,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
	slots := make(chan struct{}, 32)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		origins := r.Header.Values("Origin")
		host := strings.ToLower(r.Host)
		if (host != u.Host && host != u.Host+":443") || len(origins) > 1 ||
			(len(origins) == 1 && origins[0] != origin) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "unsupported host or origin", http.StatusForbidden)
			return
		}
		if r.URL.RequestURI() != "/mcp" || r.URL.IsAbs() {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "Use Streamable HTTP POST at /mcp. The web interface is at /.", http.StatusMethodNotAllowed)
			return
		}
		if r.ContentLength > 64<<10 {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		if len(r.Header.Values("Content-Encoding")) != 0 || len(r.Header.Values("Content-Type")) != 1 {
			http.Error(w, "expected uncompressed JSON", http.StatusUnsupportedMediaType)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			w.Header().Set("Retry-After", "3")
			http.Error(w, "busy, retry shortly", http.StatusServiceUnavailable)
			return
		}
		h.ServeHTTP(privateResponse{w}, r)
	}), nil
}

// The SDK sets no-cache on successful requests. Keep these responses out of
// shared and browser caches, including when the SDK writes its own headers.
type privateResponse struct{ http.ResponseWriter }

func (w privateResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w privateResponse) protect() {
	w.Header().Set("Cache-Control", "no-store")
}

func (w privateResponse) Write(p []byte) (int, error) {
	w.protect()
	return w.ResponseWriter.Write(p)
}

func (w privateResponse) WriteHeader(code int) {
	w.protect()
	w.ResponseWriter.WriteHeader(code)
}

func (w privateResponse) Flush() {
	w.protect()
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

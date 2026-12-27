package lookup

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/html/charset"
	"golang.org/x/net/proxy"
	"golang.org/x/time/rate"
)

const maxHTML = 512 << 10
const maxImage = 384 << 10

type PreviewInput struct {
	URL string `json:"url" jsonschema:"One public HTTP or HTTPS URL at a bare Tor v3 service address. Default port only. No credentials or private links. The server receives this URL."`
}

type PreviewInfo struct {
	Status     string `json:"status"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Observed   string `json:"observed_at"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	MIME       string `json:"mime_type,omitempty"`
}

// Preview uses the Tor dialer but cannot read or expand configured aliases.
// The separate worker receives HTML only. It never receives the requested URL.
type Preview struct {
	tor    proxy.ContextDialer
	worker string
	limit  *rate.Limiter
	slot   chan struct{}
}

func (s *OnionServices) NewPreview(socket string) (*Preview, error) {
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket || socket == "/" {
		return nil, errors.New("preview requires an absolute Unix socket path")
	}
	return &Preview{tor: s.dial, worker: socket, limit: rate.NewLimiter(rate.Every(6*time.Second), 1), slot: make(chan struct{}, 1)}, nil
}

var errPreviewURL = errors.New("expected one HTTP or HTTPS v3 onion URL without credentials or a nonstandard port")

func previewURL(raw string) (*url.URL, string, error) {
	if len(raw) == 0 || len(raw) > 2048 || strings.Contains(raw, "\\") || strings.IndexFunc(raw, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		return nil, "", errPreviewURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.Host == "" || !Validate(OnionInput{Address: u.Hostname()}).Valid {
		return nil, "", errPreviewURL
	}
	port := "80"
	if u.Scheme == "https" {
		port = "443"
	} else if u.Scheme != "http" {
		return nil, "", errPreviewURL
	}
	if u.Host != u.Hostname() && u.Host != u.Hostname()+":"+port {
		return nil, "", errPreviewURL
	}
	u.Host = strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	u.Fragment, u.RawFragment = "", ""
	if u.Path == "" {
		u.Path = "/"
	}
	return u, net.JoinHostPort(u.Host, port), nil
}

// Only a single GET through SOCKS is permitted. No DNS, redirects, user headers,
// cookies, automatic retries on a pooled connection or direct fallback.
func (p *Preview) Capture(ctx context.Context, in PreviewInput) (PreviewInfo, []byte, error) {
	u, destination, err := previewURL(in.URL)
	if err != nil {
		return PreviewInfo{}, nil, err
	}
	select {
	case p.slot <- struct{}{}:
		defer func() { <-p.slot }()
	default:
		return PreviewInfo{}, nil, errors.New("preview busy, retry later")
	}
	if !p.limit.Allow() {
		return PreviewInfo{}, nil, errors.New("preview rate limited, retry later")
	}
	fetch, cancel := context.WithTimeout(ctx, 37*time.Second)
	defer cancel()
	tr := &http.Transport{
		DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16 << 10, TLSHandshakeTimeout: 12 * time.Second,
		DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			if addr != destination {
				return nil, errors.New("unexpected service")
			}
			return p.tor.DialContext(fetch, "tcp", addr)
		},
	}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(fetch, http.MethodGet, u.String(), nil)
	if err != nil {
		return PreviewInfo{}, nil, errPreviewURL
	}
	req.Header.Set("Accept", "text/html")
	req.Header.Set("User-Agent", "NameMux-Preview/1")
	req.Header.Set("Accept-Encoding", "identity")
	client := http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	result := PreviewInfo{Observed: time.Now().UTC().Format(time.RFC3339), Status: "unreachable"}
	if err != nil {
		if ctx.Err() != nil {
			return PreviewInfo{}, nil, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			result.Status = "timeout"
		}
		return result, nil, nil
	}
	defer resp.Body.Close()
	result.HTTPStatus = resp.StatusCode
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		result.Status = "redirect"
		return result, nil, nil
	}
	typ, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	encoding := strings.ToLower(resp.Header.Get("Content-Encoding"))
	if err != nil || typ != "text/html" || resp.Header.Get("Content-Disposition") != "" || (encoding != "" && encoding != "identity") {
		result.Status = "unsupported_content"
		return result, nil, nil
	}
	if resp.ContentLength > maxHTML {
		result.Status = "too_large"
		return result, nil, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTML+1))
	resp.Body.Close()
	if err != nil || len(body) == 0 {
		result.Status = "read_failed"
		if errors.Is(fetch.Err(), context.DeadlineExceeded) {
			result.Status = "timeout"
		}
		return result, nil, nil
	}
	cancel()
	if len(body) > maxHTML {
		result.Status = "too_large"
		return result, nil, nil
	}
	decoded, err := charset.NewReader(bytes.NewReader(body), resp.Header.Get("Content-Type"))
	if err != nil {
		result.Status = "unsupported_content"
		return result, nil, nil
	}
	html, err := limited(decoded, maxHTML)
	if err != nil || len(html) == 0 {
		result.Status = "too_large"
		return result, nil, nil
	}
	raw, kind, err := renderHTML(ctx, p.worker, html)
	if err != nil {
		return PreviewInfo{}, nil, errors.New("offline renderer unavailable")
	}
	result.Width, result.Height, result.MIME = 1200, 800, kind
	result.Status = "rendered"
	return result, raw, nil
}

// One length-prefixed document in, one size-bounded image out, on a fixed Unix
// socket. No commands, URLs, metadata, network destinations or files are returned.
func renderHTML(ctx context.Context, worker string, html []byte) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", worker)
	if err != nil {
		return nil, "", err
	}
	defer conn.Close()
	closeConn := context.AfterFunc(ctx, func() { conn.Close() })
	defer closeConn()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, "", err
	}
	header := binary.BigEndian.AppendUint32(nil, uint32(len(html)))
	if _, err := io.Copy(conn, io.MultiReader(bytes.NewReader(header), bytes.NewReader(html))); err != nil {
		return nil, "", err
	}
	body, err := limited(conn, maxImage)
	if err != nil {
		return nil, "", err
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil || (format != "png" && format != "jpeg") || config.Width != 1200 || config.Height != 800 {
		return nil, "", errors.New("invalid image")
	}
	return body, "image/" + format, nil
}

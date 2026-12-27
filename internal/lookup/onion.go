package lookup

import (
	"cmp"
	"context"
	"crypto/sha3"
	"encoding/base32"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/proxy"
	"golang.org/x/time/rate"
)

type OnionInput struct {
	Address string `json:"address" jsonschema:"One bare v3 onion service hostname with .onion suffix. Validated locally only."`
}

type Validation struct {
	Valid  bool   `json:"valid"`
	Reason string `json:"reason"`
}

// Validate checks Tor's v3 address encoding locally. It does not test reachability,
// establish control of a service, or return the address in the result.
func Validate(in OnionInput) Validation {
	name := strings.TrimSuffix(in.Address, ".")
	if len(name) != 62 || !strings.EqualFold(name[56:], ".onion") {
		return Validation{false, "expected a 56-character service label followed by .onion"}
	}
	for _, b := range []byte(name[:56]) {
		if b >= 128 {
			return Validation{false, "non-ASCII service label"}
		}
	}
	decoded, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(name[:56]))
	if err != nil || len(decoded) != 35 {
		return Validation{false, "invalid base32 service label"}
	}
	if decoded[34] != 3 {
		return Validation{false, "unsupported address version"}
	}
	payload := append([]byte(".onion checksum"), decoded[:32]...)
	sum := sha3.Sum256(append(payload, decoded[34]))
	if sum[0] != decoded[32] || sum[1] != decoded[33] {
		return Validation{false, "checksum mismatch"}
	}
	return Validation{true, "valid v3 format, version and checksum"}
}

type ServiceInput struct {
	Alias string `json:"alias,omitempty" jsonschema:"An operator-configured service alias. Omit to list available aliases locally. URLs and hostnames are not accepted."`
}

type ServiceResult struct {
	Aliases    []string `json:"aliases,omitempty"`
	Alias      string   `json:"alias,omitempty"`
	Status     string   `json:"status"`
	HTTPStatus int      `json:"http_status,omitempty"`
	Observed   string   `json:"observed_at,omitempty"`
}

type OnionServices struct {
	hosts map[string]string
	dial  proxy.ContextDialer
	limit *rate.Limiter
}

var aliasRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// NewOnionServices configures the Tor connection and the fixed service aliases.
// Only the optional preview tool accepts a URL, with its own validation.
func NewOnionServices(entries []string, socks string) (*OnionServices, error) {
	services := &OnionServices{hosts: map[string]string{}, limit: rate.NewLimiter(rate.Every(5*time.Second), 2)}
	for _, value := range entries {
		alias, path, ok := strings.Cut(value, "=")
		if !ok || !aliasRE.MatchString(alias) || services.hosts[alias] != "" || !filepath.IsAbs(path) {
			return nil, errors.New("each onion service must use a unique alias=/absolute/path/to/hostname")
		}
		before, err := os.Stat(path)
		if err != nil || !before.Mode().IsRegular() || before.Size() > 128 {
			return nil, errors.New("expected a small regular hostname file")
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, errors.New("could not read configured onion hostname file")
		}
		info, err := f.Stat()
		if err != nil || !os.SameFile(before, info) || !info.Mode().IsRegular() || info.Size() > 128 {
			f.Close()
			return nil, errors.New("expected a small regular hostname file")
		}
		data, err := limited(f, 128)
		f.Close()
		name := strings.ToLower(strings.TrimSpace(string(data)))
		if err != nil || !Validate(OnionInput{Address: name}).Valid {
			return nil, errors.New("invalid configured onion service address")
		}
		services.hosts[alias] = strings.TrimSuffix(name, ".")
	}
	addr := cmp.Or(socks, "127.0.0.1:9050")
	network := "tcp"
	if pathname, ok := strings.CutPrefix(addr, "unix:"); ok {
		if !filepath.IsAbs(pathname) {
			return nil, errors.New("SOCKS socket path must be absolute")
		}
		network, addr = "unix", pathname
	} else {
		parsed, err := netip.ParseAddrPort(addr)
		if err != nil || !parsed.Addr().IsLoopback() || parsed.Port() == 0 || parsed.Addr().Zone() != "" {
			return nil, errors.New("SOCKS requires a loopback IP and port or unix:/absolute/path")
		}
	}
	dialer, err := proxy.SOCKS5(network, addr, nil, &net.Dialer{Timeout: 4 * time.Second})
	if err != nil {
		return nil, errors.New("could not configure SOCKS")
	}
	local, ok := dialer.(proxy.ContextDialer)
	if !ok {
		return nil, errors.New("SOCKS transport requires context support")
	}
	services.dial = local
	return services, nil
}

func (s *OnionServices) Check(ctx context.Context, in ServiceInput) (ServiceResult, error) {
	if in.Alias == "" {
		out := ServiceResult{Status: "configured"}
		for name := range s.hosts {
			out.Aliases = append(out.Aliases, name)
		}
		if len(out.Aliases) == 0 {
			out.Status = "disabled"
		}
		slices.Sort(out.Aliases)
		return out, nil
	}
	host, ok := s.hosts[in.Alias]
	if !ok {
		return ServiceResult{}, errors.New("unknown alias, omit alias to list configured services")
	}
	if !s.limit.Allow() {
		return ServiceResult{}, errors.New("service check rate limited, retry later")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	// The SOCKS proxy receives the full hostname. There is no direct fallback.
	tr := &http.Transport{
		DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16384,
		// Transport may detach its dial context from the request. Keep the
		// original deadline across the SOCKS negotiation as well.
		DialContext: func(_ context.Context, _, destination string) (net.Conn, error) {
			if destination != net.JoinHostPort(host, "80") {
				return nil, errors.New("unexpected service")
			}
			return s.dial.DialContext(ctx, "tcp", destination)
		},
	}
	defer tr.CloseIdleConnections()
	c := http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "http://"+host+"/", nil)
	if err != nil {
		return ServiceResult{}, errors.New("invalid configured service")
	}
	resp, err := c.Do(req)
	result := ServiceResult{Alias: in.Alias, Status: "unreachable", Observed: time.Now().UTC().Format(time.RFC3339)}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			result.Status = "timeout"
		}
		if ctx.Err() == context.Canceled {
			return ServiceResult{}, context.Canceled
		}
		return result, nil
	}
	resp.Body.Close()
	result.Status = "http_response"
	result.HTTPStatus = resp.StatusCode
	return result, nil
}

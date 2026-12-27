package lookup

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"time"
)

var excluded = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}

func publicIP(addr netip.Addr) bool {
	a := addr.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.Zone() != "" {
		return false
	}
	if a.Is6() && a.As16()[0]>>5 != 1 {
		return false
	}
	for _, p := range excluded {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// Only fixed public resolvers and registry endpoints use this dialer. The
// selected IP is dialed directly, without a second hostname lookup or proxy.
func publicDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || (port != "443" && port != "43") {
		return nil, errors.New("unsupported destination")
	}
	if _, err := asciiName(host, false); err != nil {
		return nil, errName
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host+".")
	if err != nil {
		return nil, errors.New("could not resolve service endpoint")
	}
	dialer := net.Dialer{Timeout: 3 * time.Second}
	for _, ip := range ips {
		if !publicIP(ip) {
			continue
		}
		if c, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port)); err == nil {
			return c, nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errors.New("no reachable public service endpoint")
}

func httpClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{DialContext: publicDial, ForceAttemptHTTP2: true,
			MaxIdleConns: 8, MaxConnsPerHost: 4, IdleConnTimeout: 60 * time.Second,
			TLSHandshakeTimeout: 4 * time.Second, MaxResponseHeaderBytes: 32768},
		Timeout:       8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func limited(r io.Reader, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil || int64(len(b)) > max {
		return nil, errors.New("unreadable or oversized response")
	}
	return b, nil
}

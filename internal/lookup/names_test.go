package lookup

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDomainBoundaries(t *testing.T) {
	for input, want := range map[string]string{
		"Foo.Example.ORG.":     "example.org",
		"www.Example。CO．JP｡":   "example.co.jp",
		"tenant.github.io":     "github.io",
		"www.bücher.de":        "xn--bcher-kva.de",
		"sub.city.kawasaki.jp": "city.kawasaki.jp",
	} {
		if got, err := registrable(input); err != nil || got != want {
			t.Errorf("registrable(%q) = %q, %v, want %q", input, got, err, want)
		}
	}
	for _, input := range []string{"co.jp", "_dmarc.example.com", "localhost", "192.0.2.1"} {
		if _, err := registrable(input); err == nil {
			t.Errorf("accepted %q as a registrable domain", input)
		}
	}
	if name, typ, err := question("_Xmpp-Server._TCP.bücher.de.", "srv"); err != nil ||
		name != "_xmpp-server._tcp.xn--bcher-kva.de." || typ != "SRV" {
		t.Fatalf("service name = %q %q, %v", name, typ, err)
	}
	if name, typ, err := question("1.1.1.1", "ptr"); err != nil || name != "1.1.1.1.in-addr.arpa." || typ != "PTR" {
		t.Fatalf("PTR = %q %q, %v", name, typ, err)
	}
}

func TestPrivateAndInvalidInputNeverUsesNetwork(t *testing.T) {
	var calls atomic.Int32
	web := &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("unexpected HTTP call")
	})}
	r, d := NewRegistry(), NewDNS()
	r.web, d.web = web, web
	r.whois = func(context.Context, string, string) ([]byte, error) {
		calls.Add(1)
		return nil, errors.New("unexpected WHOIS call")
	}
	ctx := t.Context()
	for _, name := range []string{
		"sample.onion", "HIDDEN.ONION.", "test.hidden。ＯｎＩｏＮ｡", "foo.on\u00adion",
		"device.local", "x.localhost", "local", "router.lan", "something.home.arpa",
		"sample.test", "dev.invalid", "printer.internal", "a.example", "a.unknown-tld",
		"192.168.1.1", "::1", "example.com:443", "http://example.org/", "*.example.org",
		"a@example.org", "a..example.org", "-test.example.org", "example.org..",
		"example.com\r\nnext.com", strings.Repeat("x", 64) + ".com", strings.Repeat("x.", 129) + "com",
	} {
		if _, err := d.Lookup(ctx, DNSInput{Name: name}); err == nil {
			t.Errorf("DNS accepted %q", name)
		}
		if _, err := d.Compare(ctx, CompareInput{Name: name}); err == nil {
			t.Errorf("comparison accepted %q", name)
		}
		for _, source := range []string{"auto", "whois", "rdap"} {
			if _, err := r.Registration(ctx, RegistrationInput{Name: name, Source: source}); err == nil {
				t.Errorf("%s accepted %q", source, name)
			}
		}
	}
	for _, in := range []DNSInput{{Name: "example.org", Type: "AXFR"}, {Name: "example.org", Type: "ANY"},
		{Name: "example.org", Resolver: "https://example.org"}, {Name: "hidden.onion", Type: "PTR"}} {
		if _, err := d.Lookup(ctx, in); err == nil {
			t.Errorf("accepted %+v", in)
		}
	}
	if _, err := r.Registration(ctx, RegistrationInput{Name: "example.org", Source: "http"}); err == nil {
		t.Error("accepted invalid source")
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("unexpected network operations = %d", got)
	}
}

func TestPublicAddresses(t *testing.T) {
	for _, ip := range []string{"1.1.1.1", "2606:4700:4700::1111", "::ffff:8.8.8.8"} {
		if !publicIP(netip.MustParseAddr(ip)) {
			t.Errorf("rejected %s", ip)
		}
	}
	for _, ip := range []string{"0.0.0.0", "127.1.2.3", "100.64.0.1", "169.254.169.254", "10.0.0.1", "172.16.0.1",
		"192.168.0.1", "192.0.2.1", "198.51.100.2", "203.0.113.2", "224.0.0.1", "255.255.255.255", "::1", "::ffff:10.0.0.1",
		"fc00::1", "fe80::1%zone", "2001:db8::1", "64:ff9b::1", "2002:7f00:1::1", "ff02::1"} {
		if publicIP(netip.MustParseAddr(ip)) {
			t.Errorf("accepted %s", ip)
		}
		if _, _, err := question(ip, "PTR"); err == nil {
			t.Errorf("PTR accepted %s", ip)
		}
	}
	for _, endpoint := range []string{"127.0.0.1:443", "example.com:80", "foo.onion:43", "localhost:443", "example.org"} {
		if _, err := publicDial(t.Context(), "tcp", endpoint); err == nil {
			t.Errorf("dial accepted %s", endpoint)
		}
	}
}

func TestCacheCapacityExpiryAndCancellation(t *testing.T) {
	m := newMemo[string](2)
	now := time.Unix(100, 0)
	m.now = func() time.Time { return now }
	get := func(key string, ttl time.Duration, wantHit bool) {
		t.Helper()
		got, hit, err := m.get(t.Context(), key, func() (string, time.Duration, error) { return key, ttl, nil })
		if err != nil || got != key || hit != wantHit {
			t.Fatalf("get(%q) = %q, hit %v, err %v", key, got, hit, err)
		}
	}
	get("a", time.Second, false)
	get("b", time.Minute, false)
	get("a", time.Second, true)
	get("c", time.Minute, false)
	get("b", time.Minute, true)
	get("a", time.Second, false)
	now = now.Add(time.Second)
	get("a", time.Second, false)
	get("zero", 0, false)
	get("zero", 0, false)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := m.get(ctx, "no", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled load = %v", err)
	}
	if len(m.entries) > 2 {
		t.Fatal("capacity exceeded")
	}
}

package lookup

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func record(t *testing.T, text string) dns.RR {
	t.Helper()
	v, err := dns.NewRR(text)
	if err != nil {
		t.Errorf("invalid fixture: %v", err)
	}
	return v
}

func fakeDNS(t *testing.T, respond func(string, *dns.Msg, http.Header) error) *DNS {
	t.Helper()
	d := NewDNS()
	d.web.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.Scheme != "https" || r.URL.Path != "/dns-query" || r.URL.RawQuery != "" ||
			!slices.Contains([]string{"cloudflare-dns.com", "dns.google"}, r.URL.Host) ||
			r.Header.Get("Accept") != "application/dns-message" || r.Header.Get("Content-Type") != "application/dns-message" {
			return nil, errors.New("bad DoH request")
		}
		q := new(dns.Msg)
		raw, err := io.ReadAll(r.Body)
		if err != nil || q.Unpack(raw) != nil || q.Id != 0 || len(q.Question) != 1 || q.Question[0].Qclass != dns.ClassINET || !q.RecursionDesired {
			return nil, errors.New("invalid question")
		}
		msg := new(dns.Msg).SetReply(q)
		headers := http.Header{"Content-Type": []string{"application/dns-message"}}
		if err := respond(r.URL.Host, msg, headers); err != nil {
			return nil, err
		}
		body, err := msg.Pack()
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Header: headers, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})
	return d
}

func TestDNSCacheAndAge(t *testing.T) {
	var calls atomic.Int32
	d := fakeDNS(t, func(_ string, msg *dns.Msg, h http.Header) error {
		calls.Add(1)
		if msg.Question[0].Name != "www.example.org." || msg.Question[0].Qtype != dns.TypeA {
			return errors.New("wrong question")
		}
		h.Set("Age", "7")
		msg.AuthenticatedData = true
		msg.Answer = []dns.RR{
			record(t, "www.example.org. 30 IN CNAME example.org."),
			record(t, "example.org. 120 IN A 192.0.2.11"),
		}
		return nil
	})
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d.cache.now = func() time.Time { return now }
	in := DNSInput{Name: "WWW.EXAMPLE.org"}
	row, err := d.Lookup(t.Context(), in)
	if err != nil || row.Cached || !row.AD || row.Status != "ok" || row.Expires != "2026-01-01T00:00:23Z" ||
		len(row.Records) != 2 || row.Records[0].Data != "example.org." || row.Records[1].Data != "192.0.2.11" || row.Records[1].TTL != 120 {
		t.Fatalf("initial result = %+v, %v", row, err)
	}
	now = now.Add(22 * time.Second)
	cached, err := d.Lookup(t.Context(), DNSInput{Name: "www.example.org.", Type: "a", Resolver: "Cloudflare"})
	if err != nil || !cached.Cached || cached.Observed != row.Observed || calls.Load() != 1 {
		t.Fatalf("cache result = %+v, %v", cached, err)
	}
	now = now.Add(time.Second)
	next, err := d.Lookup(t.Context(), in)
	if err != nil || next.Cached || calls.Load() != 2 || next.Observed == row.Observed {
		t.Fatalf("new result = %+v, %v", next, err)
	}
}

func TestDNSNegativeCaching(t *testing.T) {
	for _, tc := range []struct {
		code     int
		status   string
		soa, hit bool
	}{
		{dns.RcodeSuccess, "nodata", true, true}, {dns.RcodeNameError, "nxdomain", true, true},
		{dns.RcodeNameError, "nxdomain", false, false}, {dns.RcodeServerFailure, "servfail", true, false},
	} {
		t.Run(tc.status, func(t *testing.T) {
			d := fakeDNS(t, func(_ string, msg *dns.Msg, h http.Header) error {
				msg.Rcode = tc.code
				if tc.soa {
					msg.Ns = []dns.RR{record(t, "example.org. 50 IN SOA ns.example.org. hostmaster.example.org. 1 60 60 60 20")}
				}
				return nil
			})
			d.cache.now = func() time.Time { return time.Unix(0, 0) }
			in := DNSInput{Name: "www.example.org", Type: "AAAA"}
			for _, hit := range []bool{false, tc.hit} {
				v, err := d.Lookup(t.Context(), in)
				if err != nil || v.Status != tc.status || v.Cached != hit || (tc.hit && v.Expires != "1970-01-01T00:00:20Z") {
					t.Fatalf("got %+v, %v", v, err)
				}
			}
		})
	}
}

func TestDNSComparison(t *testing.T) {
	for _, tc := range []struct{ mode, verdict string }{
		{"reordered", "agree"}, {"changed", "different"}, {"nodata", "different"}, {"nxdomain", "agree"},
		{"servfail", "inconclusive"}, {"transport", "inconclusive"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			d := fakeDNS(t, func(host string, msg *dns.Msg, _ http.Header) error {
				if tc.mode == "nxdomain" {
					msg.Rcode = dns.RcodeNameError
					return nil
				}
				msg.Answer = []dns.RR{record(t, "example.org. 80 IN A 192.0.2.1"), record(t, "example.org. 80 IN A 192.0.2.2")}
				if host == "dns.google" {
					switch tc.mode {
					case "reordered":
						slices.Reverse(msg.Answer)
						msg.Answer[0].Header().Ttl = 999
					case "changed":
						msg.Answer = msg.Answer[:1]
					case "nodata":
						msg.Answer = nil
						msg.Ns = []dns.RR{record(t, "example.org. 20 IN SOA ns.example.org. hostmaster.example.org. 1 60 60 60 20")}
					case "servfail":
						msg.Answer = nil
						msg.Rcode = dns.RcodeServerFailure
					case "transport":
						return errors.New("offline")
					}
				}
				return nil
			})
			comp, err := d.Compare(t.Context(), CompareInput{Name: "example.org"})
			if err != nil || comp.Outcome != tc.verdict || len(comp.Results) != 2 ||
				comp.Results[0].Provider != "cloudflare" || comp.Results[1].Provider != "google" {
				t.Fatalf("comparison = %+v, %v", comp, err)
			}
			if tc.mode == "transport" && comp.Results[1].Status != "unavailable" {
				t.Fatal("lost transport error")
			}
		})
	}
	if slices.Equal(rrset(DNSResult{Records: []Record{{Type: "TXT", Data: "Case"}}}), rrset(DNSResult{Records: []Record{{Type: "TXT", Data: "case"}}})) {
		t.Fatal("TXT case must be preserved")
	}
}

func TestDNSRejectsBadResponses(t *testing.T) {
	for _, mode := range []string{"type", "id", "query", "truncated", "wrong-name", "oversize"} {
		t.Run(mode, func(t *testing.T) {
			d := fakeDNS(t, func(_ string, m *dns.Msg, h http.Header) error {
				switch mode {
				case "type":
					h.Set("Content-Type", "text/plain")
				case "id":
					m.Id = 8
				case "query":
					m.Response = false
				case "truncated":
					m.Truncated = true
				case "wrong-name":
					m.Question[0].Name = "other.example.org."
				case "oversize":
					for range 129 {
						m.Answer = append(m.Answer, record(t, "example.org. 1 IN A 192.0.2.1"))
					}
				}
				return nil
			})
			if _, err := d.Lookup(t.Context(), DNSInput{Name: "example.org"}); err == nil {
				t.Fatal("accepted invalid response")
			}
		})
	}
	if _, err := limited(strings.NewReader("12345"), 4); err == nil {
		t.Fatal("read beyond limit")
	}
}

func TestDNSDoesNotCacheStaleResponses(t *testing.T) {
	for _, header := range []string{"Age:50", "Age:bad", "Cache-Control:no-store", "Cache-Control:NO-CACHE", "Cache-Control:public, max-age=0"} {
		d := fakeDNS(t, func(_ string, m *dns.Msg, h http.Header) error {
			k, v, _ := strings.Cut(header, ":")
			h.Set(k, v)
			m.Answer = []dns.RR{record(t, "example.org. 30 IN A 192.0.2.1")}
			return nil
		})
		for range 2 {
			if r, err := d.Lookup(t.Context(), DNSInput{Name: "example.org"}); err != nil || r.Cached || r.Expires != "" {
				t.Errorf("%s: %+v, %v", header, r, err)
			}
		}
	}
}

func TestDNSAnswerOwnership(t *testing.T) {
	for _, bad := range [][]string{
		{"unrelated.example.org. 1 IN A 192.0.2.1"},
		{"example.org. 1 IN CNAME example.org."},
		{"example.org. 1 IN CNAME a.example.org.", "example.org. 1 IN CNAME b.example.org."},
		{"example.org. 1 IN CNAME a.example.org.", "example.org. 1 IN A 192.0.2.1"},
	} {
		d := fakeDNS(t, func(_ string, m *dns.Msg, _ http.Header) error {
			for _, rr := range bad {
				m.Answer = append(m.Answer, record(t, rr))
			}
			return nil
		})
		if _, err := d.Lookup(t.Context(), DNSInput{Name: "example.org"}); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	d := fakeDNS(t, func(_ string, m *dns.Msg, _ http.Header) error {
		m.Answer = []dns.RR{record(t, "example.org. 30 IN CNAME www.example.org.")}
		return nil
	})
	v, err := d.Compare(t.Context(), CompareInput{Name: "example.org"})
	if err != nil || v.Outcome != "inconclusive" || v.Results[0].Status != "incomplete" {
		t.Fatalf("incomplete chain: %+v, %v", v, err)
	}
}

func TestCacheControl(t *testing.T) {
	h := http.Header{"Cache-Control": []string{`public, max-age="30"`}, "Age": []string{"10"}}
	if sec := cacheSeconds(h, 300); sec != 20 {
		t.Errorf("got %d seconds", sec)
	}
	if sec := cacheSeconds(h, 15); sec != 5 {
		t.Errorf("got %d seconds", sec)
	}
}

func TestSupportedTypes(t *testing.T) {
	for _, typ := range strings.Fields(allowedTypes) {
		if dns.StringToType[typ] == 0 {
			t.Errorf("missing wire code for %s", typ)
		}
	}
}

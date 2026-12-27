package lookup

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/time/rate"
)

const allowedTypes = "A AAAA CNAME MX NS SOA TXT CAA SRV PTR HTTPS SVCB DS DNSKEY DNAME NAPTR SSHFP TLSA URI LOC"

type DNSInput struct {
	Name     string `json:"name" jsonschema:"One public DNS name (IDNs accepted), or a public IP for PTR. Never send an onion name."`
	Type     string `json:"type,omitempty" jsonschema:"A (default), AAAA, CNAME, MX, NS, SOA, TXT, CAA, SRV, PTR, HTTPS, SVCB, DS, DNSKEY, DNAME, NAPTR, SSHFP, TLSA, URI or LOC."`
	Resolver string `json:"resolver,omitempty" jsonschema:"cloudflare (default) or google. No custom endpoint."`
}

type CompareInput struct {
	Name string `json:"name" jsonschema:"One public name, or a public IP for PTR."`
	Type string `json:"type,omitempty" jsonschema:"Same record types as dns_lookup. Default A."`
}

type Record struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Data string `json:"data"`
	TTL  uint32 `json:"ttl_at_fetch_seconds"`
}

type DNSResult struct {
	Question string   `json:"question"`
	Type     string   `json:"type"`
	Provider string   `json:"resolver"`
	Status   string   `json:"status"`
	Reason   string   `json:"reason,omitempty"`
	Observed string   `json:"observed_at"`
	Cached   bool     `json:"cached"`
	Expires  string   `json:"cache_expires_at,omitempty"`
	AD       bool     `json:"resolver_ad"`
	Records  []Record `json:"records,omitempty"`
}

type Comparison struct {
	Outcome string      `json:"outcome"`
	Results []DNSResult `json:"results"`
}

type DNS struct {
	web   *http.Client
	cache *memo[DNSResult]
	limit *rate.Limiter
}

func NewDNS() *DNS {
	return &DNS{web: httpClient(), cache: newMemo[DNSResult](256), limit: rate.NewLimiter(3, 8)}
}

func question(name, typ string) (string, string, error) {
	typ = strings.ToUpper(cmp.Or(typ, "A"))
	if !slices.Contains(strings.Fields(allowedTypes), typ) {
		return "", "", errors.New("unsupported DNS record type, choose from " + allowedTypes)
	}
	if typ == "PTR" {
		ip, err := netip.ParseAddr(name)
		if err != nil || !publicIP(ip) {
			return "", "", errors.New("PTR requires one public IPv4 or IPv6 address")
		}
		reverse, err := dns.ReverseAddr(ip.Unmap().String())
		return reverse, typ, err
	}
	host, err := asciiName(name, true)
	if err != nil {
		return "", "", err
	}
	return dns.Fqdn(host), typ, nil
}

func (d *DNS) Lookup(ctx context.Context, in DNSInput) (DNSResult, error) {
	q, t, err := question(in.Name, in.Type)
	if err != nil {
		return DNSResult{}, err
	}
	provider := strings.ToLower(cmp.Or(in.Resolver, "cloudflare"))
	var endpoint string
	switch provider {
	case "google":
		endpoint = "https://dns.google/dns-query"
	case "cloudflare":
		endpoint = "https://cloudflare-dns.com/dns-query"
	default:
		return DNSResult{}, errors.New("resolver must be google or cloudflare")
	}
	value, hit, err := d.cache.get(ctx, provider+"|"+t+"|"+q, func() (DNSResult, time.Duration, error) {
		if !d.limit.Allow() {
			return DNSResult{}, 0, errors.New("DNS lookup rate limited, retry later")
		}
		return d.exchange(ctx, q, t, provider, endpoint)
	})
	value.Cached = hit
	return value, err
}

func (d *DNS) exchange(ctx context.Context, q, typ, provider, endpoint string) (DNSResult, time.Duration, error) {
	empty := DNSResult{}
	query := new(dns.Msg)
	query.SetQuestion(q, dns.StringToType[typ])
	query.Id = 0
	query.AuthenticatedData = true
	wire, err := query.Pack()
	if err != nil {
		return empty, 0, errName
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(wire))
	if err != nil {
		return empty, 0, err
	}
	req.Header.Set("Accept", "application/dns-message")
	req.Header.Set("Content-Type", "application/dns-message")
	resp, err := d.web.Do(req)
	if err != nil {
		return empty, 0, errors.New("DNS over HTTPS request failed")
	}
	defer resp.Body.Close()
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != 200 || media != "application/dns-message" {
		return empty, 0, errors.New("unusable response from DNS service")
	}
	body, err := limited(resp.Body, 65535)
	if err != nil {
		return empty, 0, err
	}
	var msg dns.Msg
	if msg.Unpack(body) != nil || !msg.Response || msg.Id != query.Id || msg.Truncated ||
		msg.Opcode != dns.OpcodeQuery || len(msg.Question) != 1 ||
		!strings.EqualFold(msg.Question[0].Name, q) || msg.Question[0].Qclass != dns.ClassINET ||
		msg.Question[0].Qtype != query.Question[0].Qtype {
		return empty, 0, errors.New("invalid or mismatched DNS answer")
	}
	now := d.cache.now().UTC()
	result := DNSResult{Question: q, Type: typ, Provider: provider, Observed: now.Format(time.RFC3339),
		AD: msg.AuthenticatedData, Status: cmp.Or(strings.ToLower(dns.RcodeToString[msg.Rcode]), "error")}
	if msg.Rcode != dns.RcodeSuccess && msg.Rcode != dns.RcodeNameError {
		return result, 0, nil
	}
	// Preserve owners and aliases. TTLs, the AD bit and ordering are not part of a comparison.
	owners, terminal, err := answerOwners(q, msg.Answer)
	if err != nil {
		return empty, 0, err
	}
	ttl := uint32(300)
	hasAnswer := false
	for _, rr := range msg.Answer {
		hdr := rr.Header()
		if hdr.Class != dns.ClassINET || (hdr.Rrtype != query.Question[0].Qtype &&
			hdr.Rrtype != dns.TypeCNAME && hdr.Rrtype != dns.TypeDNAME) {
			continue
		}
		owner := strings.ToLower(hdr.Name)
		if !owners[owner] {
			// A DNAME can belong to an ancestor of the queried name. A
			// synthesized CNAME carries its target for an ordinary lookup.
			if hdr.Rrtype != dns.TypeDNAME || !dns.IsSubDomain(owner, q) {
				return empty, 0, errors.New("record does not belong to the DNS answer chain")
			}
		}
		if hdr.Rrtype == query.Question[0].Qtype && hdr.Rrtype != dns.TypeCNAME && owner != terminal {
			return empty, 0, errors.New("unexpected DNS answer owner")
		}
		if len(result.Records) >= 128 {
			return empty, 0, errors.New("answer exceeds 128 records")
		}
		data := strings.TrimPrefix(rr.String(), hdr.String())
		if len(data) > 8192 {
			return empty, 0, errors.New("record exceeds 8192 bytes")
		}
		result.Records = append(result.Records, Record{owner, dns.TypeToString[hdr.Rrtype], data, hdr.Ttl})
		ttl = min(ttl, hdr.Ttl)
		hasAnswer = hasAnswer || hdr.Rrtype == query.Question[0].Qtype
	}
	if msg.Rcode == dns.RcodeNameError && hasAnswer {
		return empty, 0, errors.New("contradictory DNS response")
	}
	if msg.Rcode == dns.RcodeSuccess {
		result.Status = "nodata"
		if hasAnswer {
			result.Status = "ok"
		}
	}
	if result.Status != "ok" {
		hasSOA := false
		for _, rr := range msg.Ns {
			if soa, ok := rr.(*dns.SOA); ok && soa.Hdr.Class == dns.ClassINET && dns.IsSubDomain(soa.Hdr.Name, terminal) {
				ttl = min(ttl, soa.Hdr.Ttl, soa.Minttl, 60)
				hasSOA = true
			}
		}
		if !hasSOA {
			ttl = 0
			if result.Status == "nodata" {
				result.Status = "incomplete"
			}
		}
	}
	ttl = cacheSeconds(resp.Header, ttl)
	lifetime := time.Duration(ttl) * time.Second
	if ttl != 0 {
		result.Expires = now.Add(lifetime).Format(time.RFC3339)
	}
	return result, lifetime, nil
}

// Follow aliases already present in the answer. Never send follow-up
// questions to names obtained from a DNS response.
func answerOwners(q string, records []dns.RR) (map[string]bool, string, error) {
	aliases := make(map[string]string)
	for _, rr := range records {
		if c, ok := rr.(*dns.CNAME); ok && c.Hdr.Class == dns.ClassINET {
			from, to := strings.ToLower(c.Hdr.Name), strings.ToLower(c.Target)
			if old, exists := aliases[from]; exists && old != to {
				return nil, "", errors.New("conflicting CNAME targets")
			}
			aliases[from] = to
		}
	}
	seen := make(map[string]bool)
	for name := strings.ToLower(q); ; name = aliases[name] {
		if seen[name] || len(seen) > 16 {
			return nil, "", errors.New("invalid or excessive CNAME chain")
		}
		seen[name] = true
		if aliases[name] == "" {
			return seen, name, nil
		}
	}
}

func cacheSeconds(header http.Header, ttl uint32) uint32 {
	for _, line := range header.Values("Cache-Control") {
		for directive := range strings.SplitSeq(line, ",") {
			key, value, _ := strings.Cut(strings.TrimSpace(directive), "=")
			switch strings.ToLower(strings.TrimSpace(key)) {
			case "no-store", "no-cache":
				return 0
			case "max-age":
				seconds, err := strconv.ParseUint(strings.Trim(strings.TrimSpace(value), `"`), 10, 32)
				if err != nil {
					return 0
				}
				ttl = min(ttl, uint32(seconds))
			}
		}
	}
	if age := header.Get("Age"); age != "" {
		seconds, err := strconv.ParseUint(age, 10, 32)
		if err != nil || seconds >= uint64(ttl) {
			return 0
		}
		ttl -= uint32(seconds)
	}
	return ttl
}

func rrset(result DNSResult) []string {
	records := make([]string, 0, len(result.Records))
	for _, rr := range result.Records {
		data := rr.Data
		switch rr.Type {
		case "CNAME", "PTR", "NS", "MX", "SRV", "SOA", "DNAME":
			data = strings.ToLower(data)
		}
		records = append(records, fmt.Sprintf("%s %s %s", rr.Name, rr.Type, data))
	}
	slices.Sort(records)
	return slices.Compact(records)
}

func (d *DNS) Compare(ctx context.Context, in CompareInput) (Comparison, error) {
	q, t, err := question(in.Name, in.Type)
	if err != nil {
		return Comparison{}, err
	}
	results := make([]DNSResult, 2)
	done := make(chan int, 2)
	for i, p := range []string{"cloudflare", "google"} {
		go func() {
			result, err := d.Lookup(ctx, DNSInput{Name: in.Name, Type: t, Resolver: p})
			if err != nil {
				result = DNSResult{Question: q, Type: t, Provider: p, Status: "unavailable", Reason: err.Error(), Observed: d.cache.now().UTC().Format(time.RFC3339)}
			}
			results[i] = result
			done <- i
		}()
	}
	<-done
	<-done
	if err := ctx.Err(); err != nil {
		return Comparison{}, err
	}
	verdict := "different"
	if results[0].Status == results[1].Status && slices.Equal(rrset(results[0]), rrset(results[1])) {
		verdict = "agree"
	}
	for _, r := range results {
		if !slices.Contains([]string{"ok", "nxdomain", "nodata"}, r.Status) {
			verdict = "inconclusive"
		}
	}
	return Comparison{verdict, results}, nil
}

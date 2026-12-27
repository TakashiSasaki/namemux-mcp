package lookup

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/time/rate"
)

const bootstrapURL = "https://data.iana.org/rdap/dns.json"

type RegistrationInput struct {
	Name   string `json:"name" jsonschema:"A public DNS name or IDN. Only its registrable domain is sent to the registry."`
	Source string `json:"source,omitempty" jsonschema:"auto (default, RDAP then plaintext WHOIS only if unsupported), rdap (HTTPS only), or whois (plaintext TCP 43)."`
}

type RegistrationResult struct {
	Domain       string   `json:"domain"`
	Source       string   `json:"source"`
	Server       string   `json:"server"`
	Status       string   `json:"status"`
	Observed     string   `json:"observed_at"`
	Cached       bool     `json:"cached"`
	Registrar    string   `json:"registrar,omitempty"`
	Created      string   `json:"created,omitempty"`
	Updated      string   `json:"updated,omitempty"`
	Expires      string   `json:"expires,omitempty"`
	Nameservers  []string `json:"nameservers,omitempty"`
	DomainStatus []string `json:"domain_status,omitempty"`
}

type Registry struct {
	web       *http.Client
	whois     func(context.Context, string, string) ([]byte, error)
	bootstrap *memo[map[string]string]
	referrals *memo[string]
	cache     *memo[RegistrationResult]
	limit     *rate.Limiter
}

func NewRegistry() *Registry {
	return &Registry{web: httpClient(), whois: queryWHOIS, bootstrap: newMemo[map[string]string](1),
		referrals: newMemo[string](128), cache: newMemo[RegistrationResult](128),
		limit: rate.NewLimiter(rate.Every(2*time.Second), 4)}
}

func (r *Registry) get(ctx context.Context, endpoint string, limit int64) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, errors.New("invalid registry endpoint")
	}
	req.Header.Set("Accept", "application/rdap+json, application/json")
	resp, err := r.web.Do(req)
	if err != nil {
		return nil, 0, errors.New("registry HTTPS request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, resp.StatusCode, fmt.Errorf("registry returned HTTP %d", resp.StatusCode)
	}
	data, err := limited(resp.Body, limit)
	return data, resp.StatusCode, err
}

func parseBootstrap(body []byte) (map[string]string, error) {
	var doc struct{ Services [][][]string }
	if json.Unmarshal(body, &doc) != nil {
		return nil, errors.New("unreadable IANA bootstrap")
	}
	out := make(map[string]string)
	for _, service := range doc.Services {
		if len(service) != 2 {
			continue
		}
		for _, endpoint := range service[1] {
			u, err := url.Parse(endpoint)
			if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" ||
				u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
				continue
			}
			if _, err := asciiName(u.Hostname(), false); err != nil {
				continue
			}
			for _, tld := range service[0] {
				out[strings.ToLower(tld)] = u.String()
			}
			break
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no HTTPS registry services in bootstrap")
	}
	return out, nil
}

func (r *Registry) Registration(ctx context.Context, in RegistrationInput) (RegistrationResult, error) {
	domain, err := registrable(in.Name)
	if err != nil {
		return RegistrationResult{}, err
	}
	method := strings.ToLower(cmp.Or(in.Source, "auto"))
	if method != "auto" && method != "rdap" && method != "whois" {
		return RegistrationResult{}, errors.New("source must be auto, rdap or whois")
	}
	tld := domain[strings.LastIndexByte(domain, '.')+1:]
	base := ""
	if method != "whois" {
		servers, _, err := r.bootstrap.get(ctx, "iana", func() (map[string]string, time.Duration, error) {
			data, _, err := r.get(ctx, bootstrapURL, 1<<20)
			if err != nil {
				return nil, 0, err
			}
			endpoints, err := parseBootstrap(data)
			return endpoints, 24 * time.Hour, err
		})
		if err != nil {
			return RegistrationResult{}, err
		}
		base = servers[tld]
		if base == "" && method == "rdap" {
			return RegistrationResult{}, errors.New("no HTTPS RDAP service in IANA bootstrap")
		}
		if base == "" {
			method = "whois"
		} else {
			method = "rdap"
		}
	}
	result, hit, err := r.cache.get(ctx, method+"|"+domain, func() (RegistrationResult, time.Duration, error) {
		if !r.limit.Allow() {
			return RegistrationResult{}, 0, errors.New("registration lookup rate limited, retry later")
		}
		row := RegistrationResult{Domain: domain, Source: method, Observed: time.Now().UTC().Format(time.RFC3339)}
		if method == "rdap" {
			err := r.rdap(ctx, base, &row)
			return row, 10 * time.Minute, err
		}
		err := r.lookupWHOIS(ctx, tld, &row)
		return row, 10 * time.Minute, err
	})
	result.Cached = hit
	return result, err
}

// The public result deliberately excludes raw responses, contacts, remarks,
// notices, links, handles and referral URLs. Registry data is untrusted text.
func clean(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 256 || strings.Contains(s, "@") || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return ""
	}
	return s
}

func addUnique(values []string, s string) []string {
	if v := clean(s); v != "" && len(values) < 64 && !slices.Contains(values, v) {
		return append(values, v)
	}
	return values
}

func (r *RegistrationResult) addNS(host string) {
	if name, err := asciiName(host, false); err == nil {
		r.Nameservers = addUnique(r.Nameservers, name)
	}
}

func (r *Registry) rdap(ctx context.Context, base string, row *RegistrationResult) error {
	endpoint, err := url.JoinPath(base, "domain", row.Domain)
	if err != nil {
		return errors.New("unusable RDAP endpoint")
	}
	row.Server = base
	body, status, err := r.get(ctx, endpoint, 2<<20)
	if status == 404 {
		row.Status = "not_found"
		return nil
	}
	if err != nil {
		return err
	}
	var doc struct {
		ObjectClassName string
		LDHName         string
		Status          []string
		Entities        []struct {
			Roles      []string
			VcardArray []json.RawMessage
		}
		Events      []struct{ EventAction, EventDate string }
		Nameservers []struct{ LDHName string }
	}
	if json.Unmarshal(body, &doc) != nil || doc.ObjectClassName != "domain" ||
		!strings.EqualFold(strings.TrimSuffix(doc.LDHName, "."), row.Domain) {
		return errors.New("unusable or mismatched domain object")
	}
	row.Status = "found"
	for _, s := range doc.Status {
		row.DomainStatus = addUnique(row.DomainStatus, s)
	}
	for _, event := range doc.Events {
		switch event.EventAction {
		case "registration":
			row.Created = clean(event.EventDate)
		case "expiration":
			row.Expires = clean(event.EventDate)
		case "last changed":
			row.Updated = clean(event.EventDate)
		}
	}
	for _, item := range doc.Nameservers {
		row.addNS(item.LDHName)
	}
	for _, ent := range doc.Entities {
		if !slices.Contains(ent.Roles, "registrar") || len(ent.VcardArray) != 2 {
			continue
		}
		var properties [][]json.RawMessage
		if json.Unmarshal(ent.VcardArray[1], &properties) != nil {
			continue
		}
		for _, field := range properties {
			var name, value string
			if len(field) == 4 && json.Unmarshal(field[0], &name) == nil && name == "fn" && json.Unmarshal(field[3], &value) == nil {
				row.Registrar = clean(value)
			}
		}
	}
	slices.Sort(row.Nameservers)
	return nil
}

func queryWHOIS(ctx context.Context, server, question string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	conn, err := publicDial(ctx, "tcp", net.JoinHostPort(server, "43"))
	if err != nil {
		return nil, errors.New("WHOIS connection failed")
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if conn.SetDeadline(deadline) != nil {
		return nil, errors.New("could not set WHOIS deadline")
	}
	if _, err := io.WriteString(conn, question+"\r\n"); err != nil {
		return nil, errors.New("WHOIS request failed")
	}
	return limited(conn, 512<<10)
}

func (r *Registry) lookupWHOIS(ctx context.Context, tld string, row *RegistrationResult) error {
	host, _, err := r.referrals.get(ctx, tld, func() (string, time.Duration, error) {
		body, err := r.whois(ctx, "whois.iana.org", tld)
		if err != nil {
			return "", 0, err
		}
		for _, line := range strings.Split(string(body), "\n") {
			key, val, ok := strings.Cut(line, ":")
			if ok && strings.EqualFold(strings.TrimSpace(key), "whois") {
				addr, err := asciiName(strings.TrimSpace(val), false)
				if err == nil {
					return addr, 24 * time.Hour, nil
				}
			}
		}
		return "", 0, errors.New("no usable WHOIS service listed by IANA")
	})
	if err != nil {
		return err
	}
	row.Server = host
	question := row.Domain
	if host == "whois.jprs.jp" {
		question += "/e"
	}
	body, err := r.whois(ctx, host, question)
	if err != nil {
		return err
	}
	return parseWHOIS(body, row)
}

func parseWHOIS(body []byte, row *RegistrationResult) error {
	lines := bufio.NewScanner(bytes.NewReader(body))
	found, negative := false, false
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" || strings.HasPrefix(line, "%") || strings.HasPrefix(line, "#") {
			continue
		}
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "no match for ") || lower == "no match!!" ||
			lower == "not found" || lower == "domain not found" || lower == "no data found" {
			negative = true
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if strings.HasPrefix(line, "[") {
			key, value, ok = strings.Cut(line[1:], "]")
		}
		if !ok {
			continue
		}
		key = strings.ToLower(strings.Trim(strings.TrimSpace(key), "[]"))
		value = strings.TrimSpace(value)
		switch key {
		case "domain", "domain name":
			if !strings.EqualFold(strings.TrimSuffix(value, "."), row.Domain) {
				return errors.New("mismatched WHOIS domain")
			}
			found = true
		case "name server", "nserver":
			if fields := strings.Fields(value); len(fields) > 0 {
				row.addNS(fields[0])
			}
		case "domain status", "status":
			row.DomainStatus = addUnique(row.DomainStatus, value)
		case "registrar", "sponsoring registrar":
			row.Registrar = clean(value)
		case "registered on", "created", "creation date", "registered date":
			row.Created = clean(value)
		case "updated date", "last updated", "changed":
			row.Updated = clean(value)
		case "registry expiry date", "expires on", "expiry date", "expires":
			row.Expires = clean(value)
		}
	}
	if lines.Err() != nil {
		return errors.New("invalid WHOIS response")
	}
	if !found && negative {
		row.Status = "not_found"
		return nil
	}
	if !found {
		return errors.New("no matching machine-readable WHOIS domain in the registry response")
	}
	row.Status = "found"
	slices.Sort(row.Nameservers)
	return nil
}

package lookup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

const bootstrap = `{"services":[[["org"],["https://rdap.example.org/registry/"]]]}`
const domainRecord = `{
  "objectClassName":"domain", "ldhName":"EXAMPLE.ORG",
  "entities":[
    {"roles":["registrant"],"vcardArray":["vcard",[["fn",{},"text","Private Contact"]]]},
    {"roles":["registrar"],"vcardArray":["vcard",[["fn",{},"text","Sample Registrar"],["email",{},"text","hidden@example.org"]]]}
  ],
  "status":["active","active","hidden@example.org"],
  "events":[
    {"eventAction":"registration","eventDate":"2000-01-02T00:00:00Z"},
    {"eventAction":"expiration","eventDate":"2030-01-02T00:00:00Z"},
    {"eventAction":"last changed","eventDate":"2020-01-02T00:00:00Z"}
  ],
  "nameservers":[{"ldhName":"B.example.org"},{"ldhName":"a.example.org."},{"ldhName":"b.example.org."},{"ldhName":"bad name"}],
  "notices":[{"description":["Private Note"]}],"links":[{"href":"https://other.example.org/"}]
}`

func registrationResponse(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestRDAPMinimizesDataAndCaches(t *testing.T) {
	r := NewRegistry()
	var requests atomic.Int32
	r.web.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		if req.Method != "GET" || !strings.Contains(req.Header.Get("Accept"), "application/rdap+json") {
			return nil, errors.New("unexpected request")
		}
		switch req.URL.String() {
		case bootstrapURL:
			return registrationResponse(200, bootstrap), nil
		case "https://rdap.example.org/registry/domain/example.org":
			return registrationResponse(200, domainRecord), nil
		default:
			return nil, errors.New("unexpected registry endpoint")
		}
	})
	r.whois = func(context.Context, string, string) ([]byte, error) { return nil, errors.New("unexpected WHOIS") }
	for _, source := range []string{"auto", "rdap"} {
		row, err := r.Registration(t.Context(), RegistrationInput{Name: "private.example.org.", Source: source})
		if err != nil || row.Domain != "example.org" || row.Status != "found" || row.Source != "rdap" || row.Cached != (source == "rdap") ||
			row.Registrar != "Sample Registrar" || !slices.Equal(row.Nameservers, []string{"a.example.org", "b.example.org"}) ||
			!slices.Equal(row.DomainStatus, []string{"active"}) || row.Created == "" || row.Updated == "" || row.Expires == "" {
			t.Fatalf("registry result = %+v, %v", row, err)
		}
		body, _ := json.Marshal(row)
		for _, bad := range []string{"Private", "private.", "@", "other.example.org", "entities", "vcard"} {
			if strings.Contains(string(body), bad) {
				t.Errorf("result contains %q", bad)
			}
		}
	}
	if count := requests.Load(); count != 2 {
		t.Fatalf("got %d HTTP requests, want 2", count)
	}
}

func TestRDAPErrorsDoNotDowngradeToWHOIS(t *testing.T) {
	for _, tc := range []struct {
		label                       string
		bootstrapStatus, rdapStatus int
		body                        string
	}{
		{"bootstrap-down", 503, 0, ""}, {"redirect", 200, 302, ""}, {"not-found", 200, 404, ""},
		{"rate-limited", 200, 429, ""}, {"wrong-domain", 200, 200, `{"objectClassName":"domain","ldhName":"wrong.org"}`},
		{"wrong-object", 200, 200, `{"objectClassName":"entity","ldhName":"example.org"}`},
	} {
		t.Run(tc.label, func(t *testing.T) {
			r := NewRegistry()
			var whois atomic.Int32
			r.web.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() == bootstrapURL {
					return registrationResponse(tc.bootstrapStatus, bootstrap), nil
				}
				resp := registrationResponse(tc.rdapStatus, tc.body)
				if tc.rdapStatus == 302 {
					resp.Header.Set("Location", "https://other.example.org/")
				}
				return resp, nil
			})
			r.whois = func(context.Context, string, string) ([]byte, error) {
				whois.Add(1)
				return nil, errors.New("unexpected WHOIS")
			}
			v, err := r.Registration(t.Context(), RegistrationInput{Name: "example.org"})
			if whois.Load() != 0 {
				t.Fatal("unexpected plaintext fallback")
			}
			if tc.rdapStatus == 404 {
				if err != nil || v.Status != "not_found" || v.Source != "rdap" {
					t.Fatalf("got %+v, %v", v, err)
				}
			} else if err == nil {
				t.Fatalf("accepted %+v", v)
			}
		})
	}
}

func TestBootstrapEndpointSelection(t *testing.T) {
	for _, url := range []string{"http://rdap.example.org/", "https://127.0.0.1/", "https://rdap.example.org:4443/",
		"https://u@rdap.example.org/", "https://service.onion/", "https://rdap.example.org/?q=1", "https://rdap.example.org/#f"} {
		data := []byte(`{"services":[[["org"],["` + url + `"]]]}`)
		if _, err := parseBootstrap(data); err == nil {
			t.Errorf("accepted %q", url)
		}
	}
}

func TestWHOISReferralAndJPRS(t *testing.T) {
	r := NewRegistry()
	r.web.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != bootstrapURL {
			return nil, errors.New("unexpected HTTPS endpoint")
		}
		return registrationResponse(200, bootstrap), nil
	})
	var requests atomic.Int32
	r.whois = func(_ context.Context, host, q string) ([]byte, error) {
		requests.Add(1)
		switch {
		case host == "whois.iana.org" && q == "jp":
			return []byte("domain: JP\r\nwhois: whois.jprs.jp\r\n"), nil
		case host == "whois.jprs.jp" && q == "example.jp/e":
			return []byte("[Domain Name] EXAMPLE.JP\r\n[Registrant] Private Contact\r\n[Name Server] NS1.EXAMPLE.JP\r\n[Registered Date] 2001/01/01\r\n[Expires on] 2030/01/01\r\n[Status] Active\r\n[Last Updated] 2026/01/01\r\n"), nil
		}
		return nil, errors.New("unexpected WHOIS question")
	}
	if _, err := r.Registration(t.Context(), RegistrationInput{Name: "example.jp", Source: "rdap"}); err == nil || requests.Load() != 0 {
		t.Fatal("explicit RDAP must not send plaintext")
	}
	for _, source := range []string{"auto", "whois"} {
		row, err := r.Registration(t.Context(), RegistrationInput{Name: "www.example.jp", Source: source})
		if err != nil || row.Source != "whois" || row.Server != "whois.jprs.jp" || row.Status != "found" || row.Cached != (source == "whois") ||
			row.Registrar != "" || row.Created != "2001/01/01" || row.Expires != "2030/01/01" || row.Updated != "2026/01/01" ||
			!slices.Equal(row.Nameservers, []string{"ns1.example.jp"}) {
			t.Fatalf("got %+v, %v", row, err)
		}
	}
	if count := requests.Load(); count != 2 {
		t.Errorf("sent %d WHOIS requests", count)
	}
}

func TestWHOISSummary(t *testing.T) {
	row := RegistrationResult{Domain: "example.org"}
	data := []byte("Domain Name: EXAMPLE.ORG\r\nRegistrar: Sample Registrar\r\nRegistrar WHOIS Server: other.example.org\r\nRegistrant Email: hidden@example.org\r\nName Server: ONE.example.org 192.0.2.2\r\nCreation Date: 2020-05-01\r\nDomain Status: active\r\n")
	if err := parseWHOIS(data, &row); err != nil || row.Registrar != "Sample Registrar" || !slices.Equal(row.Nameservers, []string{"one.example.org"}) || row.Created != "2020-05-01" {
		t.Fatalf("got %+v, %v", row, err)
	}
	for _, body := range []string{"No match for \"EXAMPLE.ORG\".", "No match!!", "Domain Not Found"} {
		row := RegistrationResult{Domain: "example.org"}
		if err := parseWHOIS([]byte(body), &row); err != nil || row.Status != "not_found" {
			t.Errorf("negative response %q: %v", body, err)
		}
	}
	for _, body := range []string{"% Please try later", "Limited access", "Domain name: wrong.org", "Domain: example.org\nDomain: other.org"} {
		row := RegistrationResult{Domain: "example.org"}
		if err := parseWHOIS([]byte(body), &row); err == nil {
			t.Errorf("accepted %q", body)
		}
	}
}

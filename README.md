# NameMux

[日本語](README.ja.md) · [MCP client guide](docs/guide.md) · [Deployment](docs/web.md) · [MIT License](LICENSE)

NameMux is a read-only [Model Context Protocol](https://modelcontextprotocol.io/) server for public DNS, domain registration and Tor v3 onion addresses. The server is a single Go binary. A [Japanese web app](docs/web.md) and an isolated image renderer are optional. The default transport is stdio. No API key, database or Tor process is needed for DNS, registration or offline address validation.

For example, when reviewing a web deployment, use `dns_compare` to see what two public resolvers return. Check each answer against the intended address. A successful DNS lookup alone cannot tell you whether HTTPS or the application works.

## Quick start

Use Go 1.26 or newer with a current patch release. Install from the main branch or build a checkout.

```sh
go install github.com/TakashiSasaki/namemux-mcp@main
```

```sh
git clone https://github.com/TakashiSasaki/namemux-mcp.git
cd namemux-mcp
mkdir -p bin
go build -trimpath -o bin/namemux-mcp .
./bin/namemux-mcp -version
```

Point your MCP client at the absolute path to the executable. For clients that use `mcpServers`, a minimal stdio configuration looks like this.

```json
{
  "mcpServers": {
    "namemux": {
      "command": "/absolute/path/to/namemux-mcp"
    }
  }
}
```

The client starts the process and communicates over stdin and stdout. For an offline check, list the tools, read `namemux://guide` and call `onion_service_status` with `{}`. An unconfigured server returns `{"status":"disabled"}`.

## Five default tools and an optional preview

| Tool | Example arguments | What to look for |
|---|---|---|
| `dns_lookup` | `{"name":"example.org","type":"AAAA","resolver":"google"}` | Records, owner names, original TTLs, resolver AD flag and observation time |
| `dns_compare` | `{"name":"example.org","type":"A"}` | Both answers and `agree`, `different` or `inconclusive` |
| `domain_registration` | `{"name":"www.example.org","source":"rdap"}` | Registry domain, source, status, available dates, registrar and nameservers |
| `onion_validate` | `{"address":"invalid.onion"}` | A local format, version and checksum check. The example intentionally returns `valid: false` |
| `onion_service_status` | `{}` or `{"alias":"docs"}` | Configured aliases, or an HTTP status through local Tor for one configured service |

The five default tools return MCP structured content and equivalent JSON text. With a [preview worker](renderer/README.md), `onion_preview` accepts one public onion `url` and returns structured metadata and an MCP image block when rendering succeeds. See the [client guide](docs/guide.md) for status codes and examples. The binary embeds this Markdown as `namemux://guide`.

### DNS

`dns_lookup` defaults to A at Cloudflare. Select `google` for Google Public DNS. `dns_compare` asks both over [DNS over HTTPS](https://www.rfc-editor.org/rfc/rfc8484.html). It compares record sets independently of order and TTL. Two matching NXDOMAIN responses count as agreement. A timeout, an incomplete answer or a resolver failure produces an inconclusive comparison.

Supported types are A, AAAA, CNAME, MX, NS, SOA, TXT, CAA, SRV, PTR, HTTPS, SVCB, DS, DNSKEY, DNAME, NAPTR, SSHFP, TLSA, URI and LOC. For PTR enter one public IPv4 or IPv6 address. Internationalized names and service labels such as `_dmarc.example.org` are supported.

Use one public name per request. The input checks exclude URLs, wildcard searches, private IP reverse lookups, onion names and unrecognized top-level domains. The server uses fixed resolvers and has no zone transfer or enumeration interface. The AD flag comes from the resolver. NameMux does not validate DNSSEC itself.

### Registration

NameMux uses the ICANN section of the [Public Suffix List](https://publicsuffix.org/) to select the registry domain. For example, `www.example.co.jp` becomes `example.co.jp`. Choose the source according to the disclosure you allow.

| `source` | Network behavior |
|---|---|
| `rdap` | HTTPS only. Uses the [IANA RDAP bootstrap registry](https://data.iana.org/rdap/dns.json). |
| `auto` (default) | Uses RDAP when a usable HTTPS service is listed. Falls back to **plaintext WHOIS** only when no such service is listed for the TLD. A network error, HTTP 404 or rate limit does not trigger a downgrade. |
| `whois` | Asks `whois.iana.org` for the TLD's registry and queries that service over [unencrypted TCP port 43](https://www.rfc-editor.org/rfc/rfc3912.html). |

The summary excludes raw registry documents, registrant contacts and referral links. Redirects and further WHOIS referrals are not followed. WHOIS formats vary and an unrecognized response yields an error. Missing information cannot establish availability for purchase.

### Tor v3 services

`onion_validate` accepts one bare hostname. It checks the [Tor v3 address encoding](https://spec.torproject.org/rend-spec/encoding-onion-addresses.html) in memory. Validation establishes neither reachability nor ownership. Keep private addresses out of client transcripts.

Service checks are opt-in. Give the process a file containing **only** the address of a service you manage. Keep private keys and Tor's data directory inaccessible to NameMux. Start a local Tor SOCKS client separately. Configure equivalent arguments in the MCP client for stdio use.

```sh
namemux-mcp -tor-socks 127.0.0.1:9050 \
  -onion docs=/absolute/path/to/docs/hostname
```

Repeat `-onion` for more aliases. Use `-tor-socks unix:/absolute/path/to/socket` for a Unix socket. Hostname files are read at startup. Tool callers can choose only an alias. For a status check the SOCKS proxy receives the hostname and NameMux issues `HEAD /` on port 80 with a 45-second deadline. There is no direct connection fallback, redirect following or response body in the result.

## Web app and public MCP endpoint

For a worked Linux deployment, see the Japanese guides to [Caddy and systemd](docs/deployment.ja.md), [optional Tor and Chromium workers](docs/onion-deployment.ja.md) and [onion service key backups](docs/onion-key-backup.ja.md).

The [web app](docs/web.md) is installable and uses the same origin's anonymous `/mcp` endpoint. Run the Go server with `-public-origin https://names.example.org` behind a TLS reverse proxy and a service-manager-provided Unix socket. This is a separate transport from the authenticated local listener below.

Use **Onion → アドレス検証** for a check in the browser, including offline. **Onion → ページ画像** sends one v3 HTTP(S) URL to the server for a GET through Tor when `-preview-socket` is configured. Supply only public URLs. The server receives the path and query. The offline worker renders the first 1200 × 800 pixels of HTML with inline styles. Standard ports only, no redirects, scripts or linked assets. The maximum HTML size is 512 KiB. Previews run one at a time, with at least six seconds between starts.

## Optional loopback HTTP

For a local client that supports Streamable HTTP and custom request headers, create a private bearer token file. On a Unix-like system with OpenSSL, run the following in a trusted shell.

```sh
umask 077
token_file=$(mktemp)
openssl rand -hex 32 > "$token_file"
namemux-mcp -listen 127.0.0.1:8765 -token-file "$token_file"
```

Use `http://127.0.0.1:8765/mcp` and set `Authorization: Bearer <token>` through the client's secret configuration. Use the contents of the file without the trailing newline. Remove the temporary file after stopping the server. The listener accepts a numeric loopback address, checks the Host header, rejects Origin headers, requires authentication and limits request bodies to 64 KiB. Use this mode only with trusted local clients. Keep the listener off public reverse proxies.

## Privacy and limits

- Only send public DNS questions. Resolvers see the full query, and the system resolver can see the endpoint hostnames. NameMux rejects normalized [`.onion` names](https://www.rfc-editor.org/rfc/rfc7686.html#section-2) before DNS or registry requests. MCP clients and their logs may retain arguments.
- Lookup results live in process memory. Up to 256 DNS entries are reused for the shortest applicable TTL, capped at five minutes for positive answers and one minute for SOA-backed negative answers. HTTP age and cache controls can shorten the duration. Up to 128 registration results are reused for ten minutes. Registry discovery data lasts up to a day. Concurrent identical lookups share the in-flight request.
- The per-process limits for uncached lookups are three DNS requests per second with a burst of eight, one registration per two seconds with a burst of four, and one fixed Tor alias check per five seconds with a burst of two. A cold comparison uses two DNS requests.
- Registries and DNS records may contain untrusted text. Treat results as data. The server never runs commands from responses.

## Development

```sh
go mod verify
go test ./...
go test -race ./...
go vet ./...
node --test scripts/web.test.mjs  # Node.js 22+
```

Tests use local fixtures, an in-memory MCP session, loopback HTTP and a simulated SOCKS5 server. Once modules are available, the tests need no external DNS, registry or Tor connectivity. The race detector requires a supported platform and cgo.

Built with the [official Go MCP SDK](https://github.com/modelcontextprotocol/go-sdk) and [miekg/dns](https://github.com/miekg/dns). Distributed under the [MIT License](LICENSE).

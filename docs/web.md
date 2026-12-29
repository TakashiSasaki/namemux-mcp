# Running the NameMux web app

The optional Japanese web interface and the public MCP transport use one HTTPS origin. The browser runs its own small Streamable HTTP client. The only server calls it makes for tools are POST requests to `/mcp`. The default onion address check uses local JavaScript even when the device is offline.

## Deployment

The Japanese [Linux deployment guide](deployment.ja.md) includes complete Caddy and systemd examples, verification requests and rollback steps. Add [Tor and an offline preview worker](onion-deployment.ja.md) only if needed. Operators hosting their own onion service can follow the [separate key backup guide](onion-key-backup.ja.md). NameMux never needs an onion service private key.

1. Build the Go binary and the static files from the same revision. Set the origin to the lowercase HTTPS hostname without a trailing slash or a port.

   ```sh
   go build -trimpath -o bin/namemux-mcp .
   python3 scripts/build-web.py https://names.example.org build/web
   ```

   The output directory must be new. The build sets the absolute app ID in `related_applications` for [installed app detection](https://developer.chrome.com/docs/capabilities/get-installed-related-apps). No package manager or build service is needed to serve the checked-in assets.

2. Use a service manager with socket activation. Supply one listening Unix stream socket on file descriptor 3 with `LISTEN_FDS=1` and `LISTEN_PID` matching the service's PID. A systemd `.socket` unit can use `ListenStream=/run/namemux-mcp.sock`, `Accept=no`, `SocketMode=0600` and `SocketUser` set to the proxy user. The matching service starts the executable with `-public-origin https://names.example.org`. Run it unprivileged. This mode intentionally requires no login or API key. Do not combine it with `-listen` or `-token-file`.
3. Serve only the generated web root at `/` on that origin. Serve the manifest as `application/manifest+json`, JavaScript as `text/javascript` or `application/javascript`, and use `Cache-Control: no-cache` for static content. Keep `/sw.js` at the origin root. Avoid rewrites to the HTML page for missing paths.
   Set `Cross-Origin-Resource-Policy: cross-origin` only on `/favicon.svg` and `/icons/icon-512.png` so web-based MCP clients can display the two public icons. Keep other static assets at `same-origin`. If you replace an icon, update its `?v=` value in `main.go` to the first 12 hex digits of that file's SHA-256. Run `go test ./...` to check the URLs returned by `initialize` against the files.
4. Forward exactly `/mcp` (no query) to the Unix socket. Preserve Host and Origin, including the absence of Origin for non-browser clients. Strip inbound cookies and authorization. Do not add CORS permissions, cache results, log request bodies, or put tool arguments in URLs. Set an upstream response timeout of at least 60 seconds. Limit bodies to 64 KiB. The server accepts up to 32 concurrent MCP requests and enforces per-tool limits.
5. Verify `initialize`, `notifications/initialized`, `tools/list` and `resources/read` for `namemux://guide`. A plain GET to `/mcp` returns HTTP 405. Use the **MCP 接続** dialog to check the advertised version and tools from the page.

Recommended headers for static files include `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff` and the following Content Security Policy.

```text
default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' blob:; base-uri 'none'; connect-src 'self'; frame-ancestors 'none'; form-action 'none'; manifest-src 'self'; worker-src 'self'
```

## Optional Tor features

Configure `-onion` for each fixed service alias and `-tor-socks` for the local client. For the page image feature, run a [separate offline worker](../renderer/README.md) and supply `-preview-socket /run/namemux-render.sock`. Use a dedicated Tor SOCKS socket constrained to onion traffic. Test with a public service you control. On hosts without a renderer, the preview tool is absent. The address validator remains available.

## Installation and updates

Install from the header button or use the browser's menu. In a standalone window or when the browser confirms installation, the page shows “✓ インストール済み”. An ordinary tab may be unable to detect an installation. The fallback dialog gives manual instructions when a native prompt is unavailable.

The service worker precaches a fixed list of files under `namemux-shell-`. It tries the network first, then uses the installed copy if offline or on a server error. It ignores POST, cross-origin and query requests. Neither MCP results nor screenshots enter Cache Storage. Closing or changing the preview releases its image URL. No local storage records queries or installation claims.

When changing the shell, bump the cache version in `web/sw.js` and keep the file list synchronized. For a release, update the manifest and client versions along with the Go binary. Keep `id`, `scope` and `start_url` stable. Test installation, an ordinary tab, standalone launch, upgrade, offline address validation, reconnection and uninstall in a disposable profile.

## Bundled dependencies

`web/sha3.js` contains the SHA3-256 export from [@noble/hashes](https://github.com/paulmillr/noble-hashes) and its MIT notice. To regenerate it from an empty temporary directory, use Node.js and the following commands. Compare the result with the checked-in file before replacing it.

```sh
npm install --no-save --ignore-scripts --no-fund --no-audit @noble/hashes@2.5.1 esbuild@0.28.2
echo "export {sha3_256} from '@noble/hashes/sha3.js';" > sha3-export.js
node_modules/.bin/esbuild sha3-export.js --bundle --format=esm --target=es2020 \
  --legal-comments=inline --charset=utf8 \
  --banner:js="/*! @noble/hashes 2.5.1 – $(cat node_modules/@noble/hashes/LICENSE) */" \
  --outfile=sha3.js
```

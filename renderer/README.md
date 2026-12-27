# Offline preview worker

`render.py` is an optional, one-shot Linux worker. It handles untrusted HTML. Use a separate, unprivileged, network-isolated service with Chromium's sandbox enabled. Without this isolation, leave `-preview-socket` unset. The Go server and the normal web interface work without a browser installation.

## Boundary

The Go process validates the address, sends one GET over the configured Tor SOCKS connection and converts the returned HTML to UTF-8. The worker only receives the document. It has no need to access Tor, the original URL, user profiles, credentials or the public network. It uses a synthetic origin, a sandboxed response with a restrictive CSP, an offline browser context and a single intercepted navigation. Embedded styles can render. Script execution, downloads, images, frames, remote fonts and additional requests are disabled.

## Worker setup

See the [Linux setup guide in Japanese](../docs/onion-deployment.ja.md) for example systemd units, Tor client settings, Chromium isolation and verification.

- Provision a root-owned Python environment with the Playwright Python package and a compatible Chromium headless shell. The tested Playwright version is 1.64.1. Set `NAMEMUX_CHROMIUM` to the absolute path to the browser. Keep both patched. Install fonts for the languages you expect.
- Use a protected Unix stream socket on the local host. Only NameMux should be able to connect. For systemd, use `Accept=yes` and `MaxConnections=1`. The matching template service uses `StandardInput=socket`, `StandardOutput=socket`, `StandardError=journal` and an absolute path to Python with `-IB /absolute/path/to/render.py`.
- Give the worker an empty, bounded, temporary writable home. Use a private network namespace, restrict address families to `AF_UNIX`, hide host sockets, application files and secrets, and remove capabilities. Use no-new-privileges, read-only system files, no core dumps and a private temp filesystem. The Chromium sandbox needs working user namespaces. Never disable its sandbox to fix startup.
- Bound the lifetime and resources of the entire process group, for example 14 seconds, 780 MiB and 128 tasks. Tear down the profile and all child processes after each invocation. The Go side allows 15 seconds for the worker.

## Wire format

Send a four-byte unsigned big-endian length followed by that many bytes of UTF-8 HTML (1–524288 bytes). The response is a single 1200 × 800 PNG or JPEG of at most 393216 bytes, terminated by EOF. There is no persistent connection or URL in the protocol. Errors return no image. Never send diagnostics to stdout or include document content in logs.

An image is a limited view of an untrusted page. Rendering does not establish the identity, safety or normal interactive appearance of the site.

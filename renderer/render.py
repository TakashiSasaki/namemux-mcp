"""One offline, sandboxed Chromium view per invocation. See README.md for isolation requirements."""

import os
import struct
import sys
from pathlib import Path

from playwright.sync_api import sync_playwright

MAX_BODY = 512 * 1024
MAX_OUTPUT = 384 * 1024
ORIGIN = "https://preview.invalid/"
CSP = (
    "sandbox; default-src 'none'; script-src 'none'; style-src 'unsafe-inline'; "
    "base-uri 'none'; form-action 'none'; frame-src 'none'; connect-src 'none'; "
    "object-src 'none'; img-src 'none'; font-src 'none'"
)


def render(body):
    executable = Path(os.environ["NAMEMUX_CHROMIUM"])
    if os.geteuid() == 0 or not executable.is_absolute():
        raise ValueError("non-root browser with explicit path required")
    with sync_playwright() as pw:
        browser = pw.chromium.launch(
            executable_path=str(executable),
            headless=True,
            chromium_sandbox=True,
            timeout=6000,
            args=[
                "--disable-gpu",
                "--disable-dev-shm-usage",
                "--disable-background-networking",
                "--disable-extensions",
                "--disable-sync",
                "--no-first-run",
            ],
        )
        try:
            context = browser.new_context(
                viewport={"width": 1200, "height": 800},
                locale="ja-JP",
                timezone_id="UTC",
                reduced_motion="reduce",
                service_workers="block",
                accept_downloads=False,
                java_script_enabled=False,
                offline=True,
                permissions=[],
            )
            page = context.new_page()
            seen = False

            def intercept(route):
                nonlocal seen
                req = route.request
                if (
                    seen
                    or req.url != ORIGIN
                    or req.method != "GET"
                    or req.resource_type != "document"
                    or req.frame != page.main_frame
                ):
                    return route.abort("blockedbyclient")
                seen = True
                route.fulfill(
                    status=200,
                    content_type="text/html; charset=utf-8",
                    body=body,
                    headers={
                        "Content-Security-Policy": CSP,
                        "Referrer-Policy": "no-referrer",
                        "Cache-Control": "no-store",
                        "X-Content-Type-Options": "nosniff",
                    },
                )

            context.route("**/*", intercept)
            page.set_default_timeout(4500)
            page.goto(ORIGIN, wait_until="load", timeout=5300)
            if page.url != ORIGIN or not seen or len(context.pages) != 1:
                raise ValueError("unexpected navigation")
            for quality in (None, 85, 64):
                args = (
                    {"type": "png"}
                    if quality is None
                    else {"type": "jpeg", "quality": quality}
                )
                data = page.screenshot(
                    **args, timeout=3500, animations="disabled", caret="hide"
                )
                if page.url != ORIGIN or len(context.pages) != 1:
                    raise ValueError("unexpected navigation")
                if 512 < len(data) <= MAX_OUTPUT:
                    return data
            raise ValueError("image too large")
        finally:
            browser.close()


def main():
    length = struct.unpack("!I", sys.stdin.buffer.read(4))[0]
    if not 0 < length <= MAX_BODY:
        return 2
    body = sys.stdin.buffer.read(length)
    if len(body) != length:
        return 2
    image = render(body)
    sys.stdout.buffer.write(image)
    sys.stdout.buffer.flush()
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Exception as exc:
        # Exception text can contain document content. Never write it to logs.
        print("Renderer failed", type(exc).__name__, file=sys.stderr)
        sys.exit(1)

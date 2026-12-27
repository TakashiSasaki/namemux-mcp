"""Build a web root for a single public origin. Requires only Python 3.9+."""

import argparse
import json
import re
import shutil
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
PUBLIC = re.compile(r"https://(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}")


def build(origin, output):
    if not PUBLIC.fullmatch(origin) or len(origin.removeprefix("https://")) > 253:
        raise ValueError("use the same HTTPS origin as -public-origin")
    source = ROOT / "web"
    if output.resolve() == source or source in output.resolve().parents:
        raise ValueError("choose a separate output directory")
    # Desktop Chromium matches the related app by its absolute manifest ID.
    # All other URLs, including the stable PWA id, stay relative to the origin.
    manifest = "manifest.webmanifest"
    data = json.loads((source / manifest).read_text(encoding="utf-8"))
    data["related_applications"][0]["id"] = origin + data["id"]
    shutil.copytree(source, output)
    (output / manifest).write_text(
        json.dumps(data, ensure_ascii=False, indent=2) + "\n", encoding="utf-8"
    )


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("origin", help="HTTPS origin without trailing slash")
    parser.add_argument("output", type=Path, help="new output directory")
    args = parser.parse_args()
    build(args.origin, args.output)

#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

"""Check rendered local links, anchors, and assets without requesting remote URLs."""
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import unquote, urlsplit

ROOT = Path(__file__).resolve().parents[2] / "build/docs/html"


class Page(HTMLParser):
    def __init__(self):
        super().__init__()
        self.links = []
        self.ids = set()

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if "id" in attrs:
            self.ids.add(attrs["id"])
        if tag in ("a", "link") and "href" in attrs:
            self.links.append(attrs["href"])
        if tag in ("img", "script") and "src" in attrs:
            self.links.append(attrs["src"])


def main():
    pages = {}
    for file in ROOT.rglob("*.html"):
        # Themes ship unrendered Jinja macros as static assets, not site pages.
        if "_static" in file.relative_to(ROOT).parts:
            continue
        page = Page()
        page.feed(file.read_text(encoding="utf-8"))
        pages[file.resolve()] = page
    if not pages:
        raise SystemExit("No generated HTML pages found; build the site first")
    errors = []
    for file, page in pages.items():
        for link in page.links:
            url = urlsplit(link)
            if url.scheme or url.netloc:
                continue
            if url.path.startswith("/"):
                target = (ROOT / unquote(url.path).lstrip("/")).resolve()
            else:
                target = (file.parent / unquote(url.path)).resolve() if url.path else file
            if target.is_dir():
                target /= "index.html"
            if not target.is_relative_to(ROOT):
                reason = "target outside generated site"
            elif not target.exists():
                reason = "missing target"
            elif url.fragment and target in pages and unquote(url.fragment) not in pages[target].ids:
                reason = "missing anchor"
            else:
                continue
            errors.append(f"{file.relative_to(ROOT)}: {reason}: {link}")
    for error in errors:
        print(error)
    print(f"Checked {len(pages)} HTML pages; {len(errors)} broken local links, assets, or anchors")
    return bool(errors)


if __name__ == "__main__":
    raise SystemExit(main())

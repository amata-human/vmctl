#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

"""Assemble declared Markdown pages; build core documentation without fetching or executing component code."""
from __future__ import annotations

import argparse
import hashlib
import json
import posixpath
import re
import shutil
import sys
import tomllib
from pathlib import Path
from urllib.parse import quote, unquote, urlsplit

from markdown_it import MarkdownIt

ROOT = Path(__file__).resolve().parents[2]
SLUG = re.compile(r"[a-z][a-z0-9-]*\Z")
IMAGE_SUFFIXES = {".png", ".svg", ".jpg", ".jpeg", ".gif", ".webp", ".ico"}


def read_toml(path: Path) -> dict:
    with path.open("rb") as stream:
        return tomllib.load(stream)


def contained(root: Path, value: str) -> Path:
    if not isinstance(value, str) or not value or Path(value).is_absolute():
        raise ValueError(f"expected a nonempty relative path, got {value!r}")
    path = (root / value).resolve()
    if not path.is_relative_to(root.resolve()):
        raise ValueError(f"path escapes repository {root}: {value}")
    return path


def title(value: object) -> str:
    if not isinstance(value, str) or not value.strip() or any(c in value for c in "\n\r<>[]"):
        raise ValueError(f"invalid navigation title: {value!r}")
    return value


def expand_manifest(root: Path, manifest: dict) -> dict:
    """Append generated JSON navigation/downloads without executing component code.

    All paths, including paths inside an include, are relative to the repository.
    Includes contain exactly nav and downloads arrays and cannot include other files.
    """
    required = {"version", "title", "source_url", "nav"}
    if (not isinstance(manifest, dict) or not required.issubset(manifest)
            or set(manifest) - required - {"downloads", "includes"}
            or manifest["version"] != 1):
        raise ValueError("manifest requires version=1, title, source_url, and nav; only downloads and includes are optional")
    expanded = {key: value for key, value in manifest.items() if key != "includes"}
    if "includes" not in manifest:
        return expanded
    if not isinstance(manifest["includes"], list):
        raise ValueError("includes must be an array of repository-relative JSON file paths")
    if not isinstance(manifest["nav"], list):
        raise ValueError("nav and children must be nonempty arrays")
    if not isinstance(manifest.get("downloads", []), list):
        raise ValueError("downloads must be an array of repository-relative file paths")
    expanded["nav"] = list(manifest["nav"])
    expanded["downloads"] = list(manifest.get("downloads", []))
    seen = set()

    def unique_object(pairs):
        value = {}
        for key, item in pairs:
            if key in value:
                raise ValueError(f"duplicate JSON key: {key}")
            value[key] = item
        return value

    def reject_constant(value):
        raise ValueError(f"invalid JSON constant: {value}")

    for value in manifest["includes"]:
        path = contained(root, value)
        if not path.is_file():
            raise ValueError(f"missing manifest include: {path}")
        if path in seen:
            raise ValueError(f"manifest include declared twice: {path}")
        seen.add(path)
        try:
            included = json.loads(path.read_text(encoding="utf-8"),
                                  object_pairs_hook=unique_object, parse_constant=reject_constant)
        except (OSError, ValueError) as error:
            raise ValueError(f"cannot load manifest include {path}: {error}") from error
        if (not isinstance(included, dict) or set(included) != {"nav", "downloads"}
                or not isinstance(included["nav"], list) or not isinstance(included["downloads"], list)):
            raise ValueError(f"manifest include requires exactly nav and downloads arrays: {path}")
        expanded["nav"].extend(included["nav"])
        expanded["downloads"].extend(included["downloads"])
    return expanded


def load_manifest(root: Path, path: Path) -> dict:
    """Read a TOML manifest and expand its repository-contained JSON includes."""
    return expand_manifest(root, read_toml(path))


def validate_manifest(root: Path, manifest: dict) -> list[Path]:
    manifest = expand_manifest(root, manifest)
    title(manifest["title"])
    url = urlsplit(manifest["source_url"])
    if url.scheme != "https" or not url.netloc or url.query or url.fragment:
        raise ValueError("source_url must be an HTTPS source-browser URL without query or fragment")
    pages = []

    def walk(nodes):
        if not isinstance(nodes, list) or not nodes:
            raise ValueError("nav and children must be nonempty arrays")
        for node in nodes:
            if not isinstance(node, dict):
                raise ValueError("navigation entries must be tables")
            title(node.get("title"))
            if set(node) == {"title", "path"}:
                path = contained(root, node["path"])
                if path.suffix != ".md" or not path.is_file():
                    raise ValueError(f"missing Markdown page: {path}")
                if path in pages:
                    raise ValueError(f"page declared twice: {path}")
                if path.relative_to(root).parts[0] in {"index.md", "_navigation"}:
                    raise ValueError(f"reserved component path: {path}")
                pages.append(path)
            elif set(node) == {"title", "children"}:
                walk(node["children"])
            else:
                raise ValueError("each entry requires title and exactly one of path or children")
    walk(manifest["nav"])
    validate_downloads(root, manifest)
    return pages


def validate_downloads(root: Path, manifest: dict) -> list[Path]:
    """Only explicitly declared, repository-contained files become downloads.

    Like pages, symlinks are resolved and may only target this repository.
    Canonical paths also prevent aliases from declaring one file twice.
    """
    values = manifest.get("downloads", [])
    if not isinstance(values, list):
        raise ValueError("downloads must be an array of repository-relative file paths")
    downloads = []
    for value in values:
        path = contained(root, value)
        if not path.is_file():
            raise ValueError(f"missing download file: {path}")
        if path in downloads:
            raise ValueError(f"download declared twice: {path}")
        downloads.append(path)
    return downloads


def rewrite_markdown(text: str, source: Path, root: Path, published: set[Path],
                     output: Path, source_url: str,
                     downloads: dict[Path, tuple[str, str]] | None = None) -> str:
    """Keep published pages/downloads local; send other links to the source browser.

    Use the Markdown parser to find real destinations, excluding code. Modify
    only the prose lines containing those tokens; leave code samples untouched.
    Download mapping values are (source, HTML) URL-encoded relative paths.
    Markdown targets the source copy so MyST creates a download reference;
    raw HTML targets the stable bundle copied by Sphinx's html_extra_path.
    """
    parser = MarkdownIt("commonmark")
    env = {}
    tokens = parser.parse(text, env)
    lines = text.splitlines(keepends=True)

    def resolve(url: str, image: bool = False, html: bool = False) -> str:
        parsed = urlsplit(url)
        if parsed.scheme or parsed.netloc or not parsed.path:
            return url
        if parsed.path.startswith("/"):
            raise ValueError(f"use repository-relative links in {source}: {url}")
        target = contained(root, str(source.parent.relative_to(root) / unquote(parsed.path)))
        suffix = ("?" + parsed.query if parsed.query else "") + ("#" + parsed.fragment if parsed.fragment else "")
        if target in published:
            return str(Path(parsed.path).with_suffix(".html")) + suffix if html else url
        if not image and downloads and target in downloads:
            return downloads[target][1 if html else 0] + suffix
        if image or target.suffix.lower() in IMAGE_SUFFIXES:
            if not target.is_file():
                raise ValueError(f"missing image in {source}: {url}")
            dest = output / target.relative_to(root)
            dest.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(target, dest)
            return url
        return source_url.rstrip("/") + "/" + quote(target.relative_to(root).as_posix(), safe="/") + suffix

    def rewrite_chunk(chunk, destinations):
        # Protect inline code spans, including code containing Markdown-looking links.
        parts = re.split(r"(`+[^`]*`+)", chunk)
        for index in range(0, len(parts), 2):
            for old, image in destinations:
                new = resolve(old, image)
                if new == old:
                    continue
                pattern = r"(\]\(<?)" + re.escape(old) + r"(?=>?(?:\s|\)))"
                parts[index] = re.sub(pattern, lambda m: m.group(1) + new, parts[index])
        return "".join(parts)

    for token in reversed(tokens):
        if token.type == "inline" and token.map:
            destinations = []
            for child in token.children or []:
                if child.type == "link_open":
                    destinations.append((child.attrGet("href"), False))
                elif child.type == "image":
                    destinations.append((child.attrGet("src"), True))
            start, end = token.map
            lines[start:end] = [rewrite_chunk("".join(lines[start:end]), destinations)] + [""] * (end - start - 1)
    # Reference-style links are tracked by the parser, so code blocks are excluded.
    for ref in env.get("references", {}).values():
        start, end = ref["map"]
        old = ref["href"]
        new = resolve(old)
        lines[start:end] = ["".join(lines[start:end]).replace(old, new, 1)] + [""] * (end - start - 1)
    # HTML images/links: restrict edits to actual HTML tokens, not code blocks.
    for token in reversed(tokens):
        if token.map and (token.type == "html_block" or
                          (token.type == "inline" and any(c.type == "html_inline" for c in token.children or []))):
            start, end = token.map
            chunk = "".join(lines[start:end])
            chunk = re.sub(r'(<[^>]*?\b(src|href)=[\"\x27])([^\"\x27]+)([\"\x27])',
                           lambda m: m[1] + resolve(m[3], m[2] == "src", html=True) + m[4], chunk)
            lines[start:end] = [chunk] + [""] * (end - start - 1)
    return "".join(lines)


def write_page(path: Path, text: str):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")


def toctree(entries: list[str]) -> str:
    return "\n```{toctree}\n:maxdepth: 3\n\n" + "\n".join(entries) + "\n```\n"


def assemble(registry: Path, destination: Path, site: Path, overrides: dict[str, Path]):
    registry = registry.resolve()
    config = read_toml(registry)
    if set(config) != {"version", "components"} or config["version"] != 1:
        raise ValueError("registry requires version=1 and components")
    components = []
    ids = set()
    for component in config["components"]:
        if set(component) != {"id", "path", "manifest"}:
            raise ValueError("components require id, path, and manifest")
        name = component["id"]
        if not isinstance(name, str) or not SLUG.fullmatch(name) or name in ids:
            raise ValueError(f"invalid or duplicate component id: {name!r}")
        ids.add(name)
        root = overrides.get(name, registry.parent / component["path"]).resolve()
        manifest_path = contained(root, component["manifest"])
        manifest = load_manifest(root, manifest_path)
        pages = validate_manifest(root, manifest)
        downloads = validate_downloads(root, manifest)
        components.append((name, root, manifest_path, manifest, pages, downloads))
    if overrides.keys() - ids:
        raise ValueError(f"unknown component overrides: {sorted(overrides.keys() - ids)}")
    for reserved in ("_review_downloads", "downloads"):
        if (site / reserved).exists() or (site / reserved).is_symlink():
            raise ValueError(f"site uses reserved download directory: {site / reserved}")
    # Validation finishes before replacing any previous generated output.
    if destination.exists():
        shutil.rmtree(destination)
    shutil.copytree(site, destination)
    (destination / "_review_downloads").mkdir()
    component_entries = []
    inventory = []
    sidebar = []
    for name, root, manifest_path, manifest, pages, downloads in components:
        output = destination / "components" / name
        component_entries.append(f'{manifest["title"]} <{name}/index>')
        download_targets = {}
        for source in downloads:
            target = Path("downloads/components") / name / source.relative_to(root)
            dest = destination / "_review_downloads" / target
            dest.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(source, dest)
            download_targets[source] = target.as_posix()
        for source in pages:
            page_parent = Path("components") / name / source.relative_to(root).parent
            download_urls = {
                asset: (
                    quote(posixpath.relpath("_review_downloads/" + target, page_parent.as_posix()), safe="/"),
                    quote(posixpath.relpath(target, page_parent.as_posix()), safe="/"),
                )
                for asset, target in download_targets.items()
            }
            content = rewrite_markdown(source.read_text(encoding="utf-8"), source, root,
                                       set(pages), output, manifest["source_url"], download_urls)
            write_page(output / source.relative_to(root), content)
        def sidebar_nodes(nodes):
            result = []
            for node in nodes:
                entry = {"title": node["title"]}
                if "path" in node:
                    path = contained(root, node["path"]).relative_to(root).with_suffix("").as_posix()
                    entry["doc"] = f"components/{name}/{path}"
                else:
                    entry["children"] = sidebar_nodes(node["children"])
                result.append(entry)
            return result
        sidebar.append({"title": manifest["title"], "nodes": sidebar_nodes(manifest["nav"])})
        counter = 0
        def navigation(nodes):
            nonlocal counter
            entries = []
            for node in nodes:
                if "path" in node:
                    doc = contained(root, node["path"]).relative_to(root).with_suffix("").as_posix()
                else:
                    counter += 1
                    doc = f"_navigation/{counter}"
                    children = navigation(node["children"])
                    write_page(output / (doc + ".md"), "# " + node["title"] + "\n" + toctree(children))
                entries.append(f'{node["title"]} </components/{name}/{doc}>')
            return entries
        write_page(output / "index.md", "# " + manifest["title"] + "\n" + toctree(navigation(manifest["nav"])))
        inventory.append({"id": name, "manifest_sha256": hashlib.sha256(manifest_path.read_bytes()).hexdigest(),
                          "pages": {p.relative_to(root).as_posix(): hashlib.sha256(p.read_bytes()).hexdigest() for p in pages},
                          "downloads": {p.relative_to(root).as_posix(): hashlib.sha256(p.read_bytes()).hexdigest() for p in downloads}})
    write_page(destination / "components/index.md", "# Documentation\n\nChoose a component below.\n" + toctree(component_entries))
    write_page(destination / "_navigation.json", json.dumps(sidebar, indent=2) + "\n")
    write_page(destination.parent / "sources.json", json.dumps(inventory, indent=2) + "\n")
    return sum(len(c[4]) for c in components)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--component", action="append", default=[], metavar="ID=PATH",
                        help="override a local checkout path; no clone or fetch is performed")
    args = parser.parse_args()
    overrides = {}
    try:
        for value in args.component:
            name, path = value.split("=", 1)
            if name in overrides or not path:
                raise ValueError(f"invalid component override: {value}")
            overrides[name] = Path(path).expanduser().resolve()
        count = assemble(ROOT / "docs/site/components.toml", ROOT / "build/docs/source", ROOT / "docs/site", overrides)
    except (ValueError, OSError) as error:
        print(f"Documentation assembly failed: {error}", file=sys.stderr)
        return 1
    print(f"Assembled {count} component pages into {ROOT / '_build/source'}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

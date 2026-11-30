#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

"""Build the standalone stack schema from local YAML source files."""
from __future__ import annotations

import argparse
import json
import re
import sys
from pathlib import Path
from urllib.parse import unquote, urlsplit

import yaml
from jsonschema import Draft202012Validator
from jsonschema.exceptions import SchemaError


ROOT = Path(__file__).resolve().parent
SOURCE = ROOT / "source"
OUTPUT = ROOT / "vm.schema.json"
DIALECT = "https://json-schema.org/draft/2020-12/schema"
BUNDLE_ID = "urn:vmctl:stack:1.0"
MAP_SCHEMAS = ("properties", "patternProperties", "$defs", "dependentSchemas")
SINGLE_SCHEMAS = (
    "items", "contains", "additionalProperties", "unevaluatedProperties",
    "unevaluatedItems", "propertyNames", "not", "if", "then", "else", "contentSchema",
)
ARRAY_SCHEMAS = ("allOf", "anyOf", "oneOf", "prefixItems")
UNSUPPORTED_SCOPE = {
    "$id", "$anchor", "$dynamicAnchor", "$dynamicRef", "$recursiveAnchor", "$recursiveRef",
}


class UniqueKeyLoader(yaml.SafeLoader):
    """Reject duplicate keys instead of silently losing a schema constraint."""

    def construct_mapping(self, node, deep=False):
        self.flatten_mapping(node)
        result = {}
        for key_node, value_node in node.value:
            key = self.construct_object(key_node, deep=deep)
            if not isinstance(key, str):
                raise ValueError("mapping keys must be strings")
            if key in result:
                raise ValueError(f"duplicate YAML key: {key}")
            result[key] = self.construct_object(value_node, deep=deep)
        return result


def load_document(path: Path) -> dict:
    """Read a JSON-compatible Draft 2020-12 schema, retaining YAML diagnostics."""
    try:
        document = yaml.load(path.read_text(encoding="utf-8"), Loader=UniqueKeyLoader)
        json.dumps(document, allow_nan=False)
        if not isinstance(document, dict) or document.get("$schema") != DIALECT:
            raise ValueError(f"expected a schema object with $schema: {DIALECT}")
        Draft202012Validator.check_schema(document)
    except (OSError, ValueError, TypeError, RecursionError, yaml.YAMLError, SchemaError) as error:
        raise ValueError(f"cannot load {path}: {error}") from error
    return document


def schema_nodes(schema):
    """Visit schema locations only; annotations may contain literal $ref data."""
    if not isinstance(schema, dict):
        return
    yield schema
    for keyword in MAP_SCHEMAS:
        for child in schema.get(keyword, {}).values():
            yield from schema_nodes(child)
    for keyword in SINGLE_SCHEMAS:
        if keyword in schema:
            yield from schema_nodes(schema[keyword])
    for keyword in ARRAY_SCHEMAS:
        for child in schema.get(keyword, []):
            yield from schema_nodes(child)


def load_sources(source: Path) -> dict[Path, dict]:
    """Load stack.yaml and sibling definition files; all references stay local."""
    source = source.resolve()
    if not source.is_dir():
        raise ValueError(f"expected source directory: {source}")
    documents = {}
    for path in sorted(source.glob("*.yaml")):
        resolved = path.resolve()
        if resolved.parent != source:
            raise ValueError(f"source file escapes source directory: {path}")
        if resolved in documents:
            raise ValueError(f"duplicate source file: {path} resolves to {resolved}")
        document = load_document(path)
        if path.name != "stack.yaml" and set(document) != {"$schema", "$defs"}:
            raise ValueError(f"definition file must contain only $schema and $defs: {path}")
        for node in schema_nodes(document):
            unsupported = UNSUPPORTED_SCOPE.intersection(node)
            if unsupported:
                raise ValueError(
                    f"unsupported reference scope in {path}: {', '.join(sorted(unsupported))}; "
                    "use local file references without identifiers or anchors"
                )
            if "$schema" in node and node["$schema"] != DIALECT:
                raise ValueError(f"mixed schema dialect in {path}: {node['$schema']}")
        documents[resolved] = document
    if source / "stack.yaml" not in documents:
        raise ValueError(f"missing entry schema: {source / 'stack.yaml'}")
    return documents


def resolve_definition(ref: str, owner: Path, documents: dict[Path, dict]) -> str:
    """Resolve the supported file.yaml#/$defs/name form before flattening it."""
    uri = urlsplit(ref)
    if uri.scheme or uri.netloc or uri.query:
        raise ValueError(f"reference must name a local source file: {ref!r} in {owner}")
    filename = unquote(uri.path)
    if filename and (Path(filename).is_absolute() or Path(filename).parent != Path(".")):
        raise ValueError(f"reference must stay in the source directory: {ref!r} in {owner}")
    target = (owner.parent / filename).resolve() if filename else owner
    if target not in documents:
        raise ValueError(f"missing referenced source file: {target} (from {owner}: {ref!r})")
    fragment = unquote(uri.fragment)
    match = re.fullmatch(r"/\$defs/([^/]+)", fragment)
    if not match or re.search(r"~(?![01])", match[1]):
        raise ValueError(f"expected a #/$defs/name reference: {ref!r} in {owner}")
    name = match[1].replace("~1", "/").replace("~0", "~")
    if name not in documents[target].get("$defs", {}):
        raise ValueError(f"missing definition {name!r} in {target} (from {owner}: {ref!r})")
    return name


def build_schema(source: Path = SOURCE) -> dict:
    """Flatten domain definitions without changing constraints or annotations."""
    documents = load_sources(source)
    owners = {}
    for path, document in documents.items():
        for name in document.get("$defs", {}):
            if name in owners:
                raise ValueError(f"duplicate definition {name!r}: {owners[name]} and {path}")
            owners[name] = path

    # JSON has no aliases. Expand YAML aliases into independent occurrences so
    # rewriting a schema cannot also mutate an example or an already visited node.
    rewritten = {
        path: json.loads(json.dumps(document, allow_nan=False))
        for path, document in documents.items()
    }
    for path, document in rewritten.items():
        for node in schema_nodes(document):
            if "$ref" in node:
                name = resolve_definition(node["$ref"], path, documents)
                pointer = name.replace("~", "~0").replace("/", "~1")
                node["$ref"] = f"#/$defs/{pointer}"

    entry = rewritten[source.resolve() / "stack.yaml"]
    bundle = {"$schema": DIALECT, "$id": BUNDLE_ID, **entry}
    bundle["$defs"] = {
        name: rewritten[owner]["$defs"][name]
        for name, owner in sorted(owners.items())
    }
    Draft202012Validator.check_schema(bundle)
    return bundle


def write_schema(schema: dict, output: Path, *, check: bool = False) -> None:
    text = json.dumps(schema, ensure_ascii=False, indent=2, allow_nan=False) + "\n"
    if check:
        if not output.is_file() or output.read_text(encoding="utf-8") != text:
            raise ValueError(f"generated schema is stale: {output}; run just schema-build")
        return
    output.parent.mkdir(parents=True, exist_ok=True)
    output.write_text(text, encoding="utf-8")


def check_bundle(source: Path = SOURCE, output: Path = OUTPUT) -> None:
    """Reject a stale distribution before documentation or editor checks use it."""
    write_schema(build_schema(source), output, check=True)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", type=Path, default=SOURCE, help="directory containing stack.yaml and domain files")
    parser.add_argument("--output", type=Path, default=OUTPUT, help="standalone JSON output")
    parser.add_argument("--check", action="store_true", help="check generated output without writing it")
    args = parser.parse_args()
    try:
        write_schema(build_schema(args.source), args.output, check=args.check)
    except (OSError, ValueError, TypeError, SchemaError) as error:
        print(
            f"Cannot {'check' if args.check else 'build'} the stack schema.\n"
            f"  source directory: {args.source}\n"
            f"  output file: {args.output}\n"
            f"  system error: {error}",
            file=sys.stderr,
        )
        return 1
    print(f"{'Checked' if args.check else 'Generated'} {args.output}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

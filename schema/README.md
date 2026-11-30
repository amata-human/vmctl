<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Schema authoring

**Edit the YAML sources in `source/`.** The JSON bundle and the entire schema
section of the documentation are generated from those files and ignored by Git.

[source/stack.yaml](source/stack.yaml) defines the document root. Other source
files contain reusable `$defs`; their filenames determine reference topics.
Use ordinary JSON Schema `$ref` links such as `file.yaml#/$defs/name`, or
`#/$defs/name` within a file. References resolve relative to their source file,
and definition names must be unique across the source directory.

Each source declares its `$schema` dialect. Domain files contain only `$schema`
and `$defs`. The builder supports local file references; named anchors, dynamic
references, remote schemas, and source `$id` overrides are not supported.

## Describe the API in the schema

- Use `title` and `description` for names, property help, and operational meaning.
- Use `$comment` for guidance that validation cannot express, such as ownership,
  identity, capability requirements, and runtime support.
- Keep complete documents in the root `examples` annotation. These supply the
  walkthrough, downloads, and contextual field examples. Include examples that
  cover each public property; generation validates them and rejects missing
  field coverage.
- Keep scoped examples on individual definitions and properties where useful.
  A `default` is an annotation; validation does not insert it into a document.

Descriptions, examples, and constraints supply the generated pages. Keep field
names, examples, and resource-specific explanations out of rendering templates.
The generator derives reference topics from source files, structure diagrams
from schema references, and navigation and downloads from its generated output.

## Build and check

Run from the repository root:

```sh
just sphinx-deps       # Install locked documentation dependencies.
just schema-build     # Generate the standalone JSON bundle.
just schema-check     # Build the bundle and test source assembly.
just schema-reference # Generate the bundle and complete schema documentation.
just sphinx-test      # Regenerate schema docs and run documentation checks.
just sphinx-build     # Regenerate, build the site, and check its links.
```

`schema/build.py` writes `schema/vm.schema.json`.
`docs/tools/schema_site.py` writes the complete `docs/schema/` tree, including
its navigation/download manifest. Builds and tests regenerate these outputs
locally and in CI. Commit source, generator, and test changes; do not commit
the generated JSON or documentation.

The Go binary embeds the tracked YAML sources directly. Building it does not
require Python, the generated JSON bundle, or network access to schema files.
`vm stack validate` checks format 1.0 structure and local semantic constraints;
`vm stack config` emits normalized YAML while preserving metadata and environment
references. Both commands work without a daemon. Runtime operations for format
1.0 remain unavailable until resource ownership and execution are implemented.

After generation, open the [schema overview](../docs/schema/index.md) or
[sources and editor setup](../docs/schema/sources.md). The latter derives editor
associations from the generated examples and bundle location.

## Change the schema

Changes to stack fields, types, defaults, requirements, validation, or meaning
require the repository author's approval before implementation, including
compatibility and migration behavior. Keep descriptions, examples, and contract
tests aligned with the approved change.

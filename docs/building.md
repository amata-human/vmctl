<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Build and serve core documentation

Core documentation builds independently with Sphinx. It needs Python 3.11.5+,
uv, and just; no sibling checkout, Node.js, Fern account, or daemon is required.

From the repository root:

```sh
just sphinx-deps
just sphinx-build
just sphinx-serve
```

Open http://127.0.0.1:8000/. Supply another port with `just sphinx-serve 8001`.
The server binds to loopback. Rebuild after editing and refresh the browser.
The static files in `build/docs/html/` can be served by any static web server.

## Content ownership

Edit handwritten user-guide pages in `docs/user/` and other ordinary Markdown
pages directly. The schema section under `docs/schema/` is generated as
explained below.

`docs/docs.toml` declares the page hierarchy and can include generated JSON
manifest fragments. The assembler copies declared pages, keeps links between
published pages local, and points other source links at the repository. It also
copies referenced images and validates rendered links and heading anchors.
Run `just sphinx-test` for assembly tests.

`docs/site/` owns the core homepage, theme, and single-component registry.
The built site and the Python environment live under `build/docs/`.
The dependency versions are recorded in `docs/uv.lock`.

## Generate the schema documentation

**All schema content comes from `schema/source/`.** Edit its YAML descriptions,
`$comment` guidance, constraints, and `examples` annotations. The
[authoring guide](../schema/README.md) explains source conventions and schema
change approval.

`schema/build.py` creates the standalone JSON bundle.
`docs/tools/schema_site.py` generates the entire `docs/schema/` tree: overview,
field reference, examples and downloads, structure diagram, source/editor page,
and navigation/download manifest. Both outputs are ignored by Git.

Reference topics follow source filenames. Complete examples live in the root
schema's `examples` annotation and are validated before generation. The renderer
uses them to create downloadable YAML and contextual field examples with required
companion fields. Property descriptions supply annotations; schema references
supply the structure diagram. A new field needs example coverage in the schema,
not a separate handwritten documentation sample.

After an approved schema change:

```sh
just schema-reference
just sphinx-test
just sphinx-build
```

`just schema-reference` generates the bundle and the complete schema section.
Both `just sphinx-test` and `just sphinx-build` regenerate it automatically,
including on a fresh checkout. Commit changes to the YAML sources, generators,
and tests. Do not edit or commit generated pages, diagrams, examples, manifests,
or the JSON bundle.

## Navigation and downloads

The `includes` list in `docs/docs.toml` loads repository-relative JSON fragments.
The schema generator writes `docs/schema/manifest.json` with its `nav` and
`downloads` entries, so new topics and examples do not need a second manual
catalog. The assembler expands these fragments before validating the combined
manifest.

The optional `downloads` list declares files to package with the site. Markdown
links use Sphinx's download handling; HTML links use stable paths under
`downloads/components/`. Other source-file links retain their repository
destinations. Only declared downloads are copied, and `build/docs/sources.json`
records the source inventory.

The separate combined documentation repository owns cross-repo assembly,
Library and Examples tabs, and Fern configuration. It can consume core's
Markdown and expanded documentation manifest after generating the schema tree;
core has no dependency on it.

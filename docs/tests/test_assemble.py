# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

import importlib.util
import copy
import json
import tempfile
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location("assemble", Path(__file__).parents[1] / "tools/assemble.py")
assemble = importlib.util.module_from_spec(spec)
spec.loader.exec_module(assemble)


class AssemblyTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()
        self.repo = self.root / "component"
        self.repo.mkdir()
        (self.repo / "docs").mkdir()
        (self.repo / "README.md").write_text("# Overview\n\n[Guide](docs/guide.md#usage)\n")
        (self.repo / "docs/guide.md").write_text("# Guide\n\n## Usage\n")
        self.manifest = {
            "version": 1, "title": "Core", "source_url": "https://example.org/repo/blob/main",
            "nav": [{"title": "Start", "children": [{"title": "Overview", "path": "README.md"},
                                                       {"title": "Guide", "path": "docs/guide.md"}]}],
        }

    def test_missing_page_rejected(self):
        self.manifest["nav"][0]["children"][0]["path"] = "absent.md"
        with self.assertRaisesRegex(ValueError, "missing Markdown"):
            assemble.validate_manifest(self.repo, self.manifest)

    def test_duplicate_page_rejected(self):
        self.manifest["nav"][0]["children"].append({"title": "Again", "path": "README.md"})
        with self.assertRaisesRegex(ValueError, "declared twice"):
            assemble.validate_manifest(self.repo, self.manifest)

    def test_escape_and_symlink_rejected(self):
        outside = self.root / "private.md"
        outside.write_text("private")
        (self.repo / "escape.md").symlink_to(outside)
        for path in ["../private.md", "escape.md", str(outside)]:
            with self.subTest(path=path), self.assertRaises(ValueError):
                assemble.contained(self.repo, path)

    def test_invalid_node_rejected(self):
        self.manifest["nav"][0]["extra"] = "typo"
        with self.assertRaisesRegex(ValueError, "exactly one"):
            assemble.validate_manifest(self.repo, self.manifest)

    def test_download_manifest_rejects_invalid_files(self):
        outside = self.root / "private.yaml"
        outside.write_text("private: true\n")
        (self.repo / "escape.yaml").symlink_to(outside)
        (self.repo / "alias.md").symlink_to(self.repo / "README.md")
        invalid = [
            ("README.md", "downloads must be an array of repository-relative file paths"),
            (["absent.yaml"], f"missing download file: {self.repo / 'absent.yaml'}"),
            (["docs"], f"missing download file: {self.repo / 'docs'}"),
            (["../private.yaml"], f"path escapes repository {self.repo}: ../private.yaml"),
            (["escape.yaml"], f"path escapes repository {self.repo}: escape.yaml"),
            ([str(outside)], f"expected a nonempty relative path, got {str(outside)!r}"),
            (["README.md", "./README.md"], f"download declared twice: {self.repo / 'README.md'}"),
            (["README.md", "alias.md"], f"download declared twice: {self.repo / 'README.md'}"),
        ]
        for downloads, message in invalid:
            with self.subTest(downloads=downloads):
                self.manifest["downloads"] = downloads
                with self.assertRaises(ValueError) as error:
                    assemble.validate_manifest(self.repo, self.manifest)
                self.assertEqual(str(error.exception), message)

    def test_manifest_allows_only_documented_optional_keys(self):
        self.manifest["downloadz"] = []
        with self.assertRaises(ValueError) as error:
            assemble.validate_manifest(self.repo, self.manifest)
        self.assertEqual(str(error.exception),
                         "manifest requires version=1, title, source_url, and nav; only downloads and includes are optional")

    def test_generated_include_expands_repository_relative_paths_without_mutating_input(self):
        generated = self.repo / "docs/schema"
        generated.mkdir()
        (generated / "index.md").write_text("# Schema\n")
        (generated / "example.yaml").write_text("value: 1\n")
        include = generated / "manifest.json"
        included = {
            "nav": [{"title": "Schema", "path": "docs/schema/index.md"}],
            "downloads": ["docs/schema/example.yaml"],
        }
        include.write_text(json.dumps(included))
        self.manifest["includes"] = ["docs/schema/manifest.json"]
        before = copy.deepcopy(self.manifest)
        expanded = assemble.expand_manifest(self.repo, self.manifest)
        self.assertEqual(self.manifest, before)
        self.assertNotIn("includes", expanded)
        self.assertEqual(expanded["nav"], self.manifest["nav"] + included["nav"])
        self.assertEqual(expanded["downloads"], included["downloads"])
        self.assertEqual(assemble.validate_manifest(self.repo, self.manifest),
                         [self.repo / "README.md", self.repo / "docs/guide.md", generated / "index.md"])

    def test_include_paths_reject_missing_escaping_and_duplicate_files(self):
        include = self.repo / "docs/generated.json"
        include.write_text('{"nav": [], "downloads": []}')
        outside = self.root / "outside.json"
        outside.write_text(include.read_text())
        (self.repo / "escape.json").symlink_to(outside)
        invalid = [
            ("docs/generated.json", "includes must be an array"),
            (["absent.json"], "missing manifest include"),
            (["docs"], "missing manifest include"),
            (["../outside.json"], "path escapes repository"),
            (["escape.json"], "path escapes repository"),
            ([str(outside)], "expected a nonempty relative path"),
            (["docs/generated.json", "docs/../docs/generated.json"], "manifest include declared twice"),
        ]
        for values, message in invalid:
            with self.subTest(includes=values), self.assertRaisesRegex(ValueError, message):
                assemble.validate_manifest(self.repo, {**self.manifest, "includes": values})

    def test_include_rejects_malformed_json_unknown_keys_and_invalid_arrays(self):
        include = self.repo / "docs/generated.json"
        invalid = [
            ("{", "cannot load manifest include"),
            ('{"nav": [], "nav": [], "downloads": []}', "duplicate JSON key: nav"),
            ('{"nav": [], "downloads": [NaN]}', "invalid JSON constant: NaN"),
            ("[]", "requires exactly nav and downloads arrays"),
            ('{"nav": []}', "requires exactly nav and downloads arrays"),
            ('{"nav": [], "downloads": [], "includes": []}', "requires exactly nav and downloads arrays"),
            ('{"nav": {}, "downloads": []}', "requires exactly nav and downloads arrays"),
            ('{"nav": [], "downloads": "file.yaml"}', "requires exactly nav and downloads arrays"),
        ]
        for content, message in invalid:
            include.write_text(content)
            with self.subTest(content=content), self.assertRaisesRegex(ValueError, message):
                assemble.validate_manifest(self.repo, {**self.manifest, "includes": ["docs/generated.json"]})

    def test_included_entries_keep_normal_page_and_download_validation(self):
        include = self.repo / "docs/generated.json"
        invalid = [
            ({"nav": [{"title": "Again", "path": "README.md"}], "downloads": []}, "page declared twice"),
            ({"nav": [{"title": "Absent", "path": "missing.md"}], "downloads": []}, "missing Markdown page"),
            ({"nav": [{"title": "Outside", "path": "../outside.md"}], "downloads": []}, "path escapes repository"),
            ({"nav": [], "downloads": ["README.md", "./README.md"]}, "download declared twice"),
            ({"nav": [], "downloads": ["../outside.yaml"]}, "path escapes repository"),
        ]
        for content, message in invalid:
            include.write_text(json.dumps(content))
            with self.subTest(content=content), self.assertRaisesRegex(ValueError, message):
                assemble.validate_manifest(self.repo, {**self.manifest, "includes": ["docs/generated.json"]})

    def test_declared_download_links_are_local_and_code_stays_literal(self):
        asset = self.repo / "docs/schema file.yaml"
        asset.write_text("type: object\n")
        url = "../../../downloads/components/core/docs/schema%20file.yaml"
        source_url = "../../../_review_downloads/downloads/components/core/docs/schema%20file.yaml"
        text = '''[Schema](schema%20file.yaml)
[Schema with fragment](schema%20file.yaml#definition)
[Schema][schema]

[schema]: schema%20file.yaml

<a href="schema%20file.yaml">Schema</a>

`[Schema](schema%20file.yaml)`

```yaml
[Schema](schema%20file.yaml)
```
'''
        result = assemble.rewrite_markdown(
            text, self.repo / "docs/guide.md", self.repo, set(),
            self.root / "output", self.manifest["source_url"],
            downloads={asset: (source_url, url)},
        )
        self.assertIn(f"[Schema]({source_url})", result)
        self.assertIn(f"[Schema with fragment]({source_url}#definition)", result)
        self.assertIn(f"[schema]: {source_url}", result)
        self.assertIn(f'<a href="{url}">Schema</a>', result)
        self.assertIn("`[Schema](schema%20file.yaml)`", result)
        self.assertIn("```yaml\n[Schema](schema%20file.yaml)\n```", result)

    def prepare_assembly(self, downloads=(), includes=()):
        manifest = self.repo / "docs/docs.toml"
        manifest.write_text('''version = 1
title = "Core"
source_url = "https://example.org/repo/blob/main"
nav = [{title = "Overview", path = "README.md"}, {title = "Guide", path = "docs/guide.md"}]
downloads = ''' + json.dumps(list(downloads)) + "\n"
                            + ("includes = " + json.dumps(list(includes)) + "\n" if includes else ""))
        registry = self.root / "components.toml"
        registry.write_text('''version = 1
[[components]]
id = "core"
path = "component"
manifest = "docs/docs.toml"
''')
        site = self.root / "site"
        site.mkdir(exist_ok=True)
        (site / "index.md").write_text("# Home\n")
        return registry, self.root / "build/source", site

    def test_generated_navigation_and_downloads_refresh_without_editing_manifest(self):
        generated = self.repo / "docs/schema"
        generated.mkdir()
        include = generated / "manifest.json"
        (generated / "first.md").write_text("# First\n\n[Example](first.yaml)\n")
        (generated / "first.yaml").write_text("value: first\n")
        include.write_text(json.dumps({
            "nav": [{"title": "Schema", "children": [{"title": "First", "path": "docs/schema/first.md"}]}],
            "downloads": ["docs/schema/first.yaml"],
        }))
        registry, output, site = self.prepare_assembly(includes=["docs/schema/manifest.json"])
        manifest = self.repo / "docs/docs.toml"
        original_manifest = manifest.read_text()
        loaded = assemble.load_manifest(self.repo, manifest)
        self.assertEqual(loaded["nav"][-1]["children"][0]["path"], "docs/schema/first.md")
        self.assertEqual(assemble.assemble(registry, output, site, {}), 3)
        first = output / "components/core/docs/schema/first.md"
        self.assertIn("_review_downloads/downloads/components/core/docs/schema/first.yaml", first.read_text())
        old_download = output / "_review_downloads/downloads/components/core/docs/schema/first.yaml"
        self.assertTrue(old_download.exists())

        (generated / "second.md").write_text("# Second\n\n[Example](second.yaml)\n")
        (generated / "second.yaml").write_text("value: second\n")
        include.write_text(json.dumps({
            "nav": [{"title": "Schema", "children": [{"title": "Second", "path": "docs/schema/second.md"}]}],
            "downloads": ["docs/schema/second.yaml"],
        }))
        self.assertEqual(assemble.assemble(registry, output, site, {}), 3)
        self.assertEqual(manifest.read_text(), original_manifest)
        self.assertFalse(first.exists())
        self.assertFalse(old_download.exists())
        self.assertTrue((output / "components/core/docs/schema/second.md").exists())
        sidebar = json.loads((output / "_navigation.json").read_text())
        self.assertEqual(sidebar[0]["nodes"][-1]["children"],
                         [{"title": "Second", "doc": "components/core/docs/schema/second"}])
        inventory = json.loads((output.parent / "sources.json").read_text())
        self.assertIn("docs/schema/second.yaml", inventory[0]["downloads"])
        self.assertNotIn("docs/schema/first.yaml", inventory[0]["downloads"])

    def test_invalid_generated_include_preserves_previous_output(self):
        include = self.repo / "docs/generated.json"
        include.write_text('{"nav": [], "downloads": ["missing.yaml"]}')
        registry, output, site = self.prepare_assembly(includes=["docs/generated.json"])
        output.mkdir(parents=True)
        previous = output / "previous.txt"
        previous.write_text("keep me")
        with self.assertRaisesRegex(ValueError, "missing download file"):
            assemble.assemble(registry, output, site, {})
        self.assertEqual(previous.read_text(), "keep me")

    def test_assembly_copies_only_declared_downloads_and_removes_stale_files(self):
        asset = self.repo / "docs/schema.yaml"
        asset.write_bytes(b"# Schema\r\ntype: object\r\n")
        (self.repo / "docs/private.yaml").write_text("private: true\n")
        (self.repo / "docs/guide.md").write_text(
            "# Guide\n\n[Schema](schema.yaml)\n[Private](private.yaml)\n"
        )
        registry, output, site = self.prepare_assembly(["docs/schema.yaml"])
        assemble.assemble(registry, output, site, {})
        copied = output / "_review_downloads/downloads/components/core/docs/schema.yaml"
        self.assertEqual(copied.read_bytes(), asset.read_bytes())
        self.assertFalse((copied.parent / "private.yaml").exists())
        page = (output / "components/core/docs/guide.md").read_text()
        self.assertIn("[Schema](../../../_review_downloads/downloads/components/core/docs/schema.yaml)", page)
        self.assertIn("[Private](https://example.org/repo/blob/main/docs/private.yaml)", page)
        inventory = json.loads((output.parent / "sources.json").read_text())
        self.assertIn("docs/schema.yaml", inventory[0]["downloads"])
        self.prepare_assembly([])
        assemble.assemble(registry, output, site, {})
        self.assertFalse(copied.exists())
        self.assertIn("[Schema](https://example.org/repo/blob/main/docs/schema.yaml)",
                      (output / "components/core/docs/guide.md").read_text())

    def test_download_validation_preserves_previous_output(self):
        registry, output, site = self.prepare_assembly(["missing.yaml"])
        output.mkdir(parents=True)
        previous = output / "previous.txt"
        previous.write_text("keep me")
        with self.assertRaisesRegex(ValueError, "missing download file"):
            assemble.assemble(registry, output, site, {})
        self.assertEqual(previous.read_text(), "keep me")

    def test_download_output_cannot_overwrite_site_files(self):
        registry, output, site = self.prepare_assembly(["README.md"])
        (site / "_review_downloads").mkdir()
        (site / "_review_downloads/keep.txt").write_text("site-owned")
        with self.assertRaises(ValueError) as error:
            assemble.assemble(registry, output, site, {})
        self.assertEqual(str(error.exception),
                         f"site uses reserved download directory: {site / '_review_downloads'}")
        self.assertFalse(output.exists())

    def test_links_assets_and_code(self):
        (self.repo / "docs/logo.svg").write_text('<svg xmlns="http://www.w3.org/2000/svg"/>')
        text = '''# Test

[Guide](docs/guide.md#usage)
[Code](src/main.go)
![Logo](docs/logo.svg)
[Source][src]

[src]: src/main.go

`[Code](src/main.go)`

```sh
[Code](src/main.go)
```

<img src="docs/logo.svg">
<a href="docs/guide.md#usage">Guide</a>
'''
        output = self.root / "output"
        result = assemble.rewrite_markdown(text, self.repo / "README.md", self.repo,
                                          {self.repo / "docs/guide.md"}, output,
                                          self.manifest["source_url"])
        self.assertIn("[Guide](docs/guide.md#usage)", result)
        self.assertIn("[Code](https://example.org/repo/blob/main/src/main.go)", result)
        self.assertIn("[src]: https://example.org/repo/blob/main/src/main.go", result)
        self.assertIn('<a href="docs/guide.html#usage">Guide</a>', result)
        self.assertIn("`[Code](src/main.go)`", result)
        self.assertIn("```sh\n[Code](src/main.go)\n```", result)
        self.assertEqual((output / "docs/logo.svg").read_bytes(), (self.repo / "docs/logo.svg").read_bytes())

    def test_nested_assembly_preserves_sources_and_removes_stale_pages(self):
        manifest = self.repo / "docs/docs.toml"
        manifest.write_text('''version = 1
title = "Core"
source_url = "https://example.org/repo/blob/main"
nav = [{title = "Start", children = [{title = "Overview", path = "README.md"}, {title = "Guide", path = "docs/guide.md"}]}]
''')
        registry = self.root / "components.toml"
        registry.write_text('''version = 1
[[components]]
id = "core"
path = "component"
manifest = "docs/docs.toml"
''')
        site = self.root / "site"
        site.mkdir()
        (site / "index.md").write_text("# Home\n")
        output = self.root / "build/source"
        before = {p: p.read_bytes() for p in self.repo.rglob("*") if p.is_file()}
        self.assertEqual(assemble.assemble(registry, output, site, {}), 2)
        self.assertIn("Overview </components/core/README>",
                      (output / "components/core/_navigation/1.md").read_text())
        (output / "stale.md").write_text("stale")
        assemble.assemble(registry, output, site, {})
        self.assertFalse((output / "stale.md").exists())
        self.assertTrue((output.parent / "sources.json").is_file())
        sidebar = json.loads((output / "_navigation.json").read_text())
        self.assertEqual(sidebar[0]["nodes"][0]["children"][1],
                         {"title": "Guide", "doc": "components/core/docs/guide"})
        self.assertEqual(before, {p: p.read_bytes() for p in self.repo.rglob("*") if p.is_file()})
        with self.assertRaisesRegex(ValueError, "unknown component"):
            assemble.assemble(registry, output, site, {"typo": self.repo})
        registry.write_text(registry.read_text() + '\n[[components]]\nid = "core"\npath = "component"\nmanifest = "docs/docs.toml"\n')
        with self.assertRaisesRegex(ValueError, "duplicate component"):
            assemble.assemble(registry, output, site, {})


if __name__ == "__main__":
    unittest.main()

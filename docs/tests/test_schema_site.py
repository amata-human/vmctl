# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

"""Check that changing schema inputs updates every generated documentation surface."""
import importlib.util
import json
from pathlib import Path
import re
import tempfile
import unittest
import xml.etree.ElementTree as ET

import yaml


spec = importlib.util.spec_from_file_location("schema_site", Path(__file__).parents[1] / "tools/schema_site.py")
site = importlib.util.module_from_spec(spec)
spec.loader.exec_module(site)


class SchemaSiteTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name).resolve()
        self.source = self.root / "schema/source"
        self.source.mkdir(parents=True)
        self.output = self.root / "docs/schema"
        self.schema = {
            "$schema": "https://json-schema.org/draft/2020-12/schema",
            "title": "Fixture schema",
            "description": "A description from the schema.",
            "$comment": "Runtime status from the schema.",
            "type": "object",
            "additionalProperties": False,
            "properties": {"label": {"type": "string", "description": "A helpful label.", "default": "initial"}},
            "examples": [{"label": "sample"}],
        }
        self.save()

    def save(self):
        (self.source / "stack.yaml").write_text(yaml.safe_dump(self.schema, sort_keys=False))

    def generate(self):
        return site.generate(self.source, self.output, self.root)

    def test_schema_edits_update_pages_diagram_examples_and_navigation_together(self):
        self.generate()
        self.schema["title"] = "Changed title"
        self.schema["$comment"] = "Changed runtime status."
        self.schema["properties"] = {"target": {"$ref": "details.yaml#/$defs/target", "description": "Changed help."}}
        self.schema["examples"] = [{"target": "updated"}]
        self.save()
        (self.source / "details.yaml").write_text(yaml.safe_dump({
            "$schema": self.schema["$schema"],
            "$defs": {"target": {"type": "string", "default": "new default", "description": "A target."}},
        }))
        self.generate()
        overview = (self.output / "index.md").read_text()
        self.assertIn("# Changed title", overview)
        self.assertIn("Changed runtime status.", overview)
        self.assertIn("Changed help.", overview)
        self.assertNotIn("field-stack-label", overview)
        diagram = (self.output / "diagrams/structure.svg").read_text()
        self.assertIn(">target</text>", diagram)
        self.assertNotIn(">label</text>", diagram)
        reference = (self.output / "reference/details.md").read_text()
        self.assertIn("new default", reference)
        example = yaml.safe_load((self.output / "examples/example-1.yaml").read_text())
        self.assertEqual(example, {"target": "updated"})
        manifest = json.loads((self.output / "manifest.json").read_text())
        topics = manifest["nav"][0]["children"][1]["children"]
        self.assertIn({"title": "Details", "path": "docs/schema/reference/details.md"}, topics)
        self.assertIn("schema/source/details.yaml", manifest["downloads"])
        self.assertIn("details.yaml", (self.output / "sources.md").read_text())

    def test_removing_examples_and_modules_removes_stale_generated_files(self):
        self.schema["examples"].append({"label": "second"})
        self.save()
        extra = self.source / "extra.yaml"
        extra.write_text(yaml.safe_dump({"$schema": self.schema["$schema"], "$defs": {"unused": {"type": "string"}}}))
        self.generate()
        self.assertTrue((self.output / "reference/extra.md").exists())
        self.assertTrue((self.output / "examples/example-2.yaml").exists())
        extra.unlink()
        self.schema["examples"].pop()
        self.save()
        self.generate()
        self.assertFalse((self.output / "reference/extra.md").exists())
        self.assertFalse((self.output / "examples/example-2.yaml").exists())
        manifest = (self.output / "manifest.json").read_text()
        self.assertNotIn("extra", manifest)
        self.assertNotIn("example-2.yaml", manifest)

    def test_examples_are_annotated_from_schema_and_render_identically_to_downloads(self):
        self.generate()
        downloaded = (self.output / "examples/example-1.yaml").read_text()
        self.assertIn("# A helpful label.", downloaded)
        self.assertEqual(yaml.safe_load(downloaded), self.schema["examples"][0])
        overview = (self.output / "index.md").read_text()
        example = re.search(r"```yaml\n(.*?)\n```", overview, re.S)[1]
        self.assertEqual(yaml.safe_load(example), yaml.safe_load(downloaded))
        editor = (self.output / "sources.md").read_text()
        self.assertIn("docs/schema/examples/example-1.yaml", editor)
        self.assertNotIn("app-database.yaml", editor)

    def test_invalid_schema_example_preserves_existing_output(self):
        self.generate()
        before = {p.relative_to(self.output): p.read_bytes() for p in self.output.rglob("*") if p.is_file()}
        self.schema["examples"] = [{"label": 123}]
        self.save()
        with self.assertRaisesRegex(ValueError, "invalid reference example"):
            self.generate()
        self.assertEqual(before, {p.relative_to(self.output): p.read_bytes() for p in self.output.rglob("*") if p.is_file()})

    def test_generation_is_deterministic_checks_stale_files_and_preserves_sources(self):
        source = (self.source / "stack.yaml").read_bytes()
        self.generate()
        before = {p.relative_to(self.output): p.read_bytes() for p in self.output.rglob("*") if p.is_file()}
        self.generate()
        self.assertEqual(before, {p.relative_to(self.output): p.read_bytes() for p in self.output.rglob("*") if p.is_file()})
        self.assertEqual(source, (self.source / "stack.yaml").read_bytes())
        site.generate(self.source, self.output, self.root, check=True)
        (self.output / "index.md").write_text("stale")
        with self.assertRaisesRegex(ValueError, "site is stale: index.md"):
            site.generate(self.source, self.output, self.root, check=True)
        self.assertEqual((self.output / "index.md").read_text(), "stale")

    def test_generator_does_not_overwrite_a_handwritten_directory(self):
        self.output.mkdir(parents=True)
        handwritten = self.output / "index.md"
        handwritten.write_text("Keep this content")
        with self.assertRaisesRegex(ValueError, "not owned by this generator"):
            self.generate()
        self.assertEqual(handwritten.read_text(), "Keep this content")

    def test_diagram_treats_schema_labels_as_text(self):
        self.schema["title"] = '<script>alert("label")</script>'
        self.save()
        self.generate()
        root = ET.fromstring((self.output / "diagrams/structure.svg").read_text())
        self.assertFalse(root.findall(".//{http://www.w3.org/2000/svg}script"))
        self.assertIn(self.schema["title"], "".join(root.itertext()))

    def test_diagram_displays_constant_values_without_an_explicit_type(self):
        self.schema["properties"]["label"] = {"const": "sample", "description": "A fixed label."}
        self.save()
        self.generate()
        diagram = ET.fromstring((self.output / "diagrams/structure.svg").read_text())
        self.assertIn('constant: "sample"', "".join(diagram.itertext()))

    def test_sources_table_uses_the_same_module_slug_as_navigation(self):
        (self.source / "device_ports.yaml").write_text(yaml.safe_dump({
            "$schema": self.schema["$schema"], "$defs": {"endpoint": {"type": "string"}},
        }))
        self.generate()
        line = next(line for line in (self.output / "sources.md").read_text().splitlines()
                    if "[device_ports.yaml]" in line)
        self.assertIn("[endpoint](#schema-endpoint)", line)
        self.assertNotIn("Document root", line)
        self.assertTrue((self.output / "reference/device-ports.md").is_file())

    def test_generation_keeps_the_downloaded_bundle_in_sync(self):
        self.generate()
        bundle = self.root / "schema/vm.schema.json"
        self.assertTrue(bundle.is_file(), "site generation must create its schema download")
        self.assertEqual(json.loads(bundle.read_text())["description"], self.schema["description"])
        self.schema["description"] = "Updated bundle description."
        self.save()
        self.generate()
        self.assertEqual(json.loads(bundle.read_text())["description"], self.schema["description"])
        bundle.write_text("{}\n")
        with self.assertRaisesRegex(ValueError, "generated schema is stale"):
            site.generate(self.source, self.output, self.root, check=True)
        self.assertEqual(bundle.read_text(), "{}\n")


if __name__ == "__main__":
    unittest.main()

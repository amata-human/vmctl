# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

"""Check the local schema bundler independently of the stack field contract."""
import copy
import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import yaml
from jsonschema import Draft202012Validator
from referencing import Registry, Resource


spec = importlib.util.spec_from_file_location("schema_build", Path(__file__).parents[1] / "build.py")
build = importlib.util.module_from_spec(spec)
spec.loader.exec_module(build)


class BuildTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.source = Path(self.temporary.name).resolve() / "source"
        self.source.mkdir()
        self.output = Path(self.temporary.name) / "vm.schema.json"
        self.stack = {
            "$schema": build.DIALECT,
            "type": "object",
            "additionalProperties": False,
            "properties": {
                "name": {"$ref": "values.yaml#/$defs/text", "minLength": 3},
                "data": {"$ref": "values.yaml#/$defs/value"},
            },
        }
        self.values = {
            "$schema": build.DIALECT,
            "$defs": {
                "text": {"type": "string"},
                "value": {
                    "type": ["object", "array", "string", "null"],
                    "additionalProperties": {"$ref": "#/$defs/value"},
                    "items": {"$ref": "#/$defs/value"},
                    "default": {"$ref": "literal.yaml#/$defs/notASchema"},
                    "examples": [{"$ref": "https://example.org/literal-data", "$id": "user data"}],
                },
            },
        }
        self.write("stack.yaml", self.stack)
        self.write("values.yaml", self.values)

    def write(self, filename, document):
        (self.source / filename).write_text(yaml.safe_dump(document, sort_keys=False))

    def test_bundle_preserves_recursive_refs_siblings_and_literal_annotation_data(self):
        bundle = build.build_schema(self.source)
        self.assertEqual(bundle["$id"], build.BUNDLE_ID)
        self.assertEqual(bundle["properties"]["name"], {"$ref": "#/$defs/text", "minLength": 3})
        self.assertEqual(bundle["$defs"]["value"], self.values["$defs"]["value"])

        resources = [
            (path.as_uri(), Resource.from_contents(document))
            for path, document in build.load_sources(self.source).items()
        ]
        registry = Registry().with_resources(resources)
        modular = Draft202012Validator(
            {"$ref": (self.source / "stack.yaml").as_uri()}, registry=registry,
        )
        standalone = Draft202012Validator(bundle)
        for document, expected in (
            ({"name": "abc", "data": {"nested": [None, "text", {"deep": "value"}]}}, True),
            ({"data": {"$ref": "https://example.org/literal-data"}}, True),
            ({"name": "ab"}, False),
            ({"name": 3}, False),
            ({"data": {"nested": [1]}}, False),
            ({"other": "unknown"}, False),
        ):
            with self.subTest(document=document):
                self.assertEqual(modular.is_valid(document), expected)
                self.assertEqual(standalone.is_valid(document), expected)

    def test_build_is_deterministic_and_does_not_modify_sources(self):
        before = {path: path.read_bytes() for path in self.source.glob("*.yaml")}
        first = build.build_schema(self.source)
        second = build.build_schema(self.source)
        self.assertEqual(json.dumps(first), json.dumps(second))
        self.assertEqual({path: path.read_bytes() for path in before}, before)
        build.write_schema(first, self.output)
        self.assertEqual(json.loads(self.output.read_text()), first)
        build.check_bundle(self.source, self.output)

    def test_shared_yaml_schema_aliases_are_rewritten_independently(self):
        (self.source / "stack.yaml").write_text(
            f"$schema: {build.DIALECT}\n"
            "type: object\n"
            "properties:\n"
            "  first: &text {$ref: 'values.yaml#/$defs/text'}\n"
            "  second: *text\n"
        )
        bundle = build.build_schema(self.source)
        self.assertEqual(bundle["properties"], {
            "first": {"$ref": "#/$defs/text"},
            "second": {"$ref": "#/$defs/text"},
        })
        validator = Draft202012Validator(bundle)
        self.assertTrue(validator.is_valid({"first": "one", "second": "two"}))
        self.assertFalse(validator.is_valid({"first": "one", "second": 2}))

    def test_yaml_aliases_shared_with_annotations_keep_their_literal_data(self):
        (self.source / "stack.yaml").write_text(
            f"$schema: {build.DIALECT}\n"
            "type: object\n"
            "properties:\n"
            "  first: &text {$ref: 'values.yaml#/$defs/text'}\n"
            "examples: [*text]\n"
            "default: *text\n"
        )
        bundle = build.build_schema(self.source)
        self.assertEqual(bundle["properties"]["first"], {"$ref": "#/$defs/text"})
        self.assertEqual(bundle["examples"], [{"$ref": "values.yaml#/$defs/text"}])
        self.assertEqual(bundle["default"], {"$ref": "values.yaml#/$defs/text"})

    def test_check_reports_missing_or_stale_output_without_writing(self):
        with self.assertRaisesRegex(ValueError, "generated schema is stale"):
            build.check_bundle(self.source, self.output)
        self.assertFalse(self.output.exists())
        self.output.write_text("existing content\n")
        with self.assertRaisesRegex(ValueError, "generated schema is stale"):
            build.check_bundle(self.source, self.output)
        self.assertEqual(self.output.read_text(), "existing content\n")
        build.write_schema(build.build_schema(self.source), self.output)
        self.stack["properties"]["name"]["minLength"] = 4
        self.write("stack.yaml", self.stack)
        with self.assertRaisesRegex(ValueError, "generated schema is stale"):
            build.check_bundle(self.source, self.output)

    def test_invalid_references_identify_the_source_and_failed_target(self):
        for ref, message in (
            ("missing.yaml#/$defs/text", "missing referenced source file"),
            ("values.yaml#/$defs/missing", "missing definition 'missing'"),
            ("../outside.yaml#/$defs/text", "reference must stay in the source directory"),
            ("%2e%2e/outside.yaml#/$defs/text", "reference must stay in the source directory"),
            ("/tmp/outside.yaml#/$defs/text", "reference must stay in the source directory"),
            ("https://example.org/schema#/$defs/text", "reference must name a local source file"),
            ("values.yaml?version=2#/$defs/text", "reference must name a local source file"),
            ("values.yaml#text", "expected a #/\\$defs/name reference"),
            ("values.yaml#/$defs/invalid~2name", "expected a #/\\$defs/name reference"),
        ):
            with self.subTest(ref=ref):
                self.stack["properties"]["name"]["$ref"] = ref
                self.write("stack.yaml", self.stack)
                with self.assertRaisesRegex(ValueError, message) as caught:
                    build.build_schema(self.source)
                self.assertIn("stack.yaml", str(caught.exception))

    def test_duplicate_definitions_are_rejected_instead_of_overwritten(self):
        self.write("duplicate.yaml", {"$schema": build.DIALECT, "$defs": {"text": {"type": "number"}}})
        with self.assertRaisesRegex(ValueError, "duplicate definition 'text'") as caught:
            build.build_schema(self.source)
        self.assertIn("duplicate.yaml", str(caught.exception))
        self.assertIn("values.yaml", str(caught.exception))

    def test_definition_files_cannot_hide_root_constraints_that_would_be_dropped(self):
        self.values["type"] = "string"
        self.write("values.yaml", self.values)
        with self.assertRaisesRegex(ValueError, "definition file must contain only"):
            build.build_schema(self.source)

    def test_reference_scopes_and_mixed_dialects_are_explicitly_rejected(self):
        for key, value in (
            ("$id", "urn:example:test"), ("$anchor", "text"),
            ("$dynamicRef", "#text"), ("$dynamicAnchor", "text"),
            ("$recursiveRef", "#"), ("$recursiveAnchor", "text"),
        ):
            with self.subTest(key=key):
                values = copy.deepcopy(self.values)
                values["$defs"]["text"][key] = value
                self.write("values.yaml", values)
                with self.assertRaisesRegex(ValueError, "unsupported reference scope"):
                    build.build_schema(self.source)
        values = copy.deepcopy(self.values)
        values["$defs"]["text"]["$schema"] = "http://json-schema.org/draft-07/schema#"
        self.write("values.yaml", values)
        with self.assertRaisesRegex(ValueError, "mixed schema dialect"):
            build.build_schema(self.source)

    def test_invalid_yaml_and_non_json_values_are_rejected(self):
        prefix = f"$schema: {build.DIALECT}\n"
        for text in (
            prefix + "type: string\ntype: number\n",
            prefix + "examples: [{name: first, name: second}]\n",
            prefix + "examples: [{1: value}]\n",
            prefix + "examples: [.nan]\n",
            prefix + "examples: [2026-01-01]\n",
            prefix + "examples: &loop [*loop]\n",
            prefix + "examples: [!include file.yaml]\n",
            prefix + "type: not-a-type\n",
            "$schema: http://json-schema.org/draft-07/schema#\ntype: string\n",
        ):
            with self.subTest(text=text):
                (self.source / "stack.yaml").write_text(text)
                with self.assertRaises(ValueError) as caught:
                    build.build_schema(self.source)
                self.assertIn("stack.yaml", str(caught.exception))

    def test_missing_entry_and_source_symlink_escape_are_rejected(self):
        (self.source / "stack.yaml").unlink()
        with self.assertRaisesRegex(ValueError, "missing entry schema"):
            build.build_schema(self.source)
        self.write("stack.yaml", self.stack)
        outside = self.source.parent / "outside.yaml"
        outside.write_text(yaml.safe_dump(self.values))
        (self.source / "escape.yaml").symlink_to(outside)
        with self.assertRaisesRegex(ValueError, "source file escapes source directory"):
            build.build_schema(self.source)

    def test_cli_check_failure_has_actionable_context_and_does_not_write(self):
        result = subprocess.run(
            [sys.executable, str(build.ROOT / "build.py"), "--source", str(self.source),
             "--output", str(self.output), "--check"],
            capture_output=True, text=True, check=False,
        )
        self.assertEqual(result.returncode, 1)
        self.assertEqual(
            result.stderr,
            "Cannot check the stack schema.\n"
            f"  source directory: {self.source}\n"
            f"  output file: {self.output}\n"
            f"  system error: generated schema is stale: {self.output}; run just schema-build\n",
        )
        self.assertEqual(result.stdout, "")
        self.assertFalse(self.output.exists())


if __name__ == "__main__":
    unittest.main()

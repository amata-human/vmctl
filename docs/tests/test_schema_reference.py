# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

"""Verify generated reference fidelity, navigation, and stale-output detection."""
import copy
from html.parser import HTMLParser
import importlib.util
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import yaml
from jsonschema import Draft202012Validator


spec = importlib.util.spec_from_file_location(
    "schema_reference", Path(__file__).parents[1] / "tools/schema_reference.py"
)
reference = importlib.util.module_from_spec(spec)
spec.loader.exec_module(reference)


def fixture():
    return {
        "$schema": "https://json-schema.org/draft/2020-12/schema",
        "type": "object",
        "properties": {"machines": {"type": "object", "additionalProperties": {"$ref": "#/$defs/vm"}}},
        "$defs": {
            "vm": {
                "type": "object", "description": "A test machine.",
                "properties": {
                    "image": {"$ref": "#/$defs/text", "minLength": 3, "description": "An image."},
                    "build": {"type": "string"},
                    "enabled": {"type": "boolean", "default": False},
                    "mode": {"oneOf": [{"const": "fast", "default": "fast"}, {"const": "safe"}]},
                },
                "anyOf": [{"required": ["image"]}, {"required": ["build"]}],
                "allOf": [{"if": {"required": ["enabled"], "properties": {"enabled": {"const": True}}},
                           "then": {"required": ["mode"]}, "else": {"not": {"required": ["mode"]}}}],
            },
            "text": {"type": "string", "description": "Nonempty text.", "minLength": 1},
            "metadata": {"type": "object", "additionalProperties": {"$ref": "#/$defs/jsonValue"}},
            "jsonValue": {"anyOf": [{"type": "string"}, {"type": "object",
                                                       "additionalProperties": {"$ref": "#/$defs/jsonValue"}}]},
        },
    }


def yaml_blocks(markdown):
    return [yaml.safe_load(block) for block in re.findall(r"```yaml\n(.*?)\n```", markdown, re.DOTALL)]


class RenderedText(HTMLParser):
    def __init__(self, html):
        super().__init__(convert_charrefs=True)
        self.text = []
        self.tags = []
        self.feed(html)

    def handle_data(self, data):
        self.text.append(data)

    def handle_starttag(self, tag, attrs):
        self.tags.append(tag)


class SchemaReferenceTests(unittest.TestCase):
    def test_module_addition_and_removal_update_topics_and_definition_ownership(self):
        with tempfile.TemporaryDirectory() as temporary:
            source = Path(temporary) / "source"
            source.mkdir()
            dialect = "https://json-schema.org/draft/2020-12/schema"
            stack = {
                "$schema": dialect, "type": "object",
                "properties": {"jobs": {"$ref": "jobs.yaml#/$defs/job"}},
                "examples": [{"jobs": {"command": "run"}}],
            }
            job = {"type": "object", "properties": {"command": {
                "type": "string", "description": "Command to execute.", "default": "run",
            }}}
            (source / "stack.yaml").write_text(yaml.safe_dump(stack))
            (source / "jobs.yaml").write_text(yaml.safe_dump({"$schema": dialect, "$defs": {"job": job}}))
            original = reference.load_reference(source)
            self.assertEqual(original.groups, {"stack": [], "jobs": ["job"]})
            self.assertEqual(original.group_titles, {"stack": "Stack", "jobs": "Jobs"})
            self.assertIn("**YAML example:**", original.render()["jobs.md"])

            # A new source owns its definitions regardless of the definition name.
            stack["properties"]["sensors"] = {"$ref": "sensors.yaml#/$defs/probeUnrelated"}
            stack["examples"][0]["sensors"] = {"label": "lab"}
            (source / "stack.yaml").write_text(yaml.safe_dump(stack))
            (source / "sensors.yaml").write_text(yaml.safe_dump({
                "$schema": dialect, "$defs": {"probeUnrelated": {
                    "type": "object", "properties": {"label": {"type": "string", "description": "Sensor label."}},
                }},
            }))
            updated = reference.load_reference(source)
            self.assertEqual(updated.locations["probeUnrelated"], "sensors")
            self.assertIn("[Sensors](sensors.md)", updated.render()["index.md"])
            self.assertIn("(field-stack-sensors)=", updated.render()["stack.md"])
            output = Path(temporary) / "reference"
            reference.write_reference(updated.render(), output)

            del stack["properties"]["jobs"]
            del stack["examples"][0]["jobs"]
            (source / "stack.yaml").write_text(yaml.safe_dump(stack))
            (source / "jobs.yaml").unlink()
            updated = reference.load_reference(source)
            reference.write_reference(updated.render(), output)
            self.assertNotIn("job", updated.definitions)
            self.assertNotIn("jobs", updated.groups)
            self.assertFalse((output / "jobs.md").exists())

    def test_module_names_cannot_collide_with_the_reference_index(self):
        with tempfile.TemporaryDirectory() as temporary:
            source = Path(temporary)
            dialect = "https://json-schema.org/draft/2020-12/schema"
            (source / "stack.yaml").write_text(yaml.safe_dump({"$schema": dialect}))
            (source / "index.yaml").write_text(yaml.safe_dump({"$schema": dialect, "$defs": {}}))
            with self.assertRaisesRegex(ValueError, "reserved or duplicate page"):
                reference.load_reference(source)

    def test_cli_generates_field_reference_without_editorial_callouts(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            schema = root / "schema.yaml"
            output = root / "reference"
            document = fixture()
            document["examples"] = [{"machines": {"_node": {"image": "demo/image:1", "build": "./image",
                                                          "enabled": True, "mode": "fast"}}}]
            schema.write_text(yaml.safe_dump(document, sort_keys=False))
            result = subprocess.run(
                [sys.executable, str(reference.ROOT / "docs/tools/schema_reference.py"),
                 "--schema", str(schema), "--output", str(output)],
                capture_output=True, text=True, check=False,
            )
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual({path.name for path in output.glob("*.md")},
                             {"index.md", "stack.md", "definitions.md"})
            for page in output.glob("*.md"):
                text = page.read_text()
                for marker in ("Naming review", "naming-review", "Reviewer choice", "Open questions"):
                    with self.subTest(page=page.name, marker=marker):
                        self.assertNotIn(marker, text)
            self.assertIn("**JSON Schema:**", (output / "definitions.md").read_text())
            self.assertIn("**YAML example:**", (output / "definitions.md").read_text())

    def test_root_metadata_and_fields_follow_schema_changes(self):
        schema = fixture()
        for version in ("1.0", "2.7"):
            schema["title"] = f"Configuration {version}"
            schema["description"] = f"Format {version} documentation."
            schema["$comment"] = f"Runtime status for {version}."
            schema["properties"] = {"selector": {"const": version, "description": "Select the format."}}
            schema["examples"] = [{"selector": version}]
            pages = reference.Reference(schema).render()
            stack = pages["stack.md"]
            self.assertIn("## " + schema["title"], stack)
            self.assertIn(schema["description"], stack)
            self.assertIn(schema["$comment"], stack)
            self.assertIn("(field-stack-selector)=", stack)
            self.assertNotIn("(field-stack-machines)=", stack)
            self.assertIn(schema["examples"], yaml_blocks(stack))
            self.assertNotIn("not implemented", pages["index.md"])

    def test_ref_siblings_and_full_conditions_are_retained(self):
        schema = fixture()
        pages = reference.Reference(schema).render()
        blocks = yaml_blocks(pages["definitions.md"])
        self.assertIn({"$ref": "#/$defs/text", "minLength": 3}, blocks)
        rules = next(block for block in blocks if isinstance(block, dict) and "anyOf" in block and "allOf" in block)
        self.assertEqual(rules["anyOf"], schema["$defs"]["vm"]["anyOf"])
        self.assertEqual(rules["allOf"], schema["$defs"]["vm"]["allOf"])
        self.assertNotIn("required", rules)
        self.assertIn("[text](#schema-text)", pages["definitions.md"])
        self.assertIn("machines.<name>.image", pages["definitions.md"])
        self.assertIn("An image.", pages["definitions.md"])

    def test_defaults_preserve_false_and_do_not_choose_union_branch(self):
        rendered = reference.Reference(fixture())
        fields = fixture()["$defs"]["vm"]["properties"]
        self.assertEqual(rendered.defaults(fields["enabled"]), ["` false `"])
        self.assertEqual(rendered.defaults(fields["mode"]), [])
        mode_row = next(line for line in rendered.render()["definitions.md"].splitlines() if line.startswith("| [` mode `]"))
        self.assertIn("Not specified here", mode_row)
        self.assertIn("default: fast", rendered.render()["definitions.md"])
        self.assertIn("Default annotations do not populate values", rendered.render()["index.md"])

    def test_required_status_does_not_treat_condition_predicates_as_requirements(self):
        rendered = reference.Reference(fixture())
        node = fixture()["$defs"]["vm"]
        self.assertTrue(rendered.conditional_requirement(node, "image"))
        self.assertTrue(rendered.conditional_requirement(node, "build"))
        self.assertTrue(rendered.conditional_requirement(node, "mode"))
        self.assertFalse(rendered.conditional_requirement(node, "enabled"))
        enabled_row = next(line for line in rendered.render()["definitions.md"].splitlines() if line.startswith("| [` enabled `]"))
        self.assertIn("| Optional |", enabled_row)

    def test_recursive_refs_terminate_and_examples_are_not_followed(self):
        schema = fixture()
        schema["properties"]["metadata"] = {"$ref": "#/$defs/metadata"}
        schema["$defs"]["metadata"]["examples"] = [{"$ref": "this-is-user-data"}]
        rendered = reference.Reference(schema)
        pages = rendered.render()
        self.assertIn("metadata.<name>", rendered.paths["jsonValue"])
        self.assertIn("this-is-user-data", pages["definitions.md"])
        self.assertEqual(pages["definitions.md"].count("(schema-json-value)="), 1)
        self.assertLess(sum(map(len, pages.values())), 50000)

    def test_all_reference_links_target_existing_stable_anchors(self):
        rendered = reference.load_reference()
        pages = rendered.render()
        for filename, text in pages.items():
            for target, anchor in re.findall(r"\]\(([^()\s]*?)#([^()\s]+)\)", text):
                with self.subTest(page=filename, target=target, anchor=anchor):
                    if target:
                        self.assertIn(target, pages)
                        self.assertIn(f"({anchor})=", pages[target])
                    else:
                        self.assertEqual(sum(page.count(f"({anchor})=") for page in pages.values()), 1)
        for name in rendered.definitions:
            page = pages[rendered.locations[name] + ".md"]
            self.assertIn(f"(schema-{reference.slug(name)})=", page)

    def test_generated_cross_references_build_without_sphinx_warnings(self):
        """MyST must resolve our labels, not merely emit HTML with matching IDs."""
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            source = root / "source"
            output = source / "docs/schema/reference"
            schema = fixture()
            schema["description"] = "Description <next> & literal &copy;."
            schema["$comment"] = "Comment <next> & literal &copy;."
            schema["$defs"]["vm"]["title"] = "VM <next> & details"
            schema["$defs"]["vm"]["properties"]["image"]["description"] = "Field <next> & literal &copy;."
            pages = reference.Reference(schema).render()
            reference.write_reference(pages, output)
            (source / "conf.py").write_text(
                "extensions = ['myst_parser']\n"
                "source_suffix = {'.md': 'markdown'}\n"
                "root_doc = 'index'\n"
                "myst_heading_anchors = 6\n"
                "html_theme = 'basic'\n"
            )
            (source / "docs/schema/index.md").write_text("# Schema overview\n")
            (source / "docs/schema/sources.md").write_text("# Schema sources\n")
            schemas = source / "schema"
            schemas.mkdir()
            (schemas / "vm.schema.json").write_text('{"type": "object"}\n')
            (source / "index.md").write_text(
                "# Miniature schema reference\n\n```{toctree}\n"
                "docs/schema/index\ndocs/schema/sources\n" + "".join(
                    f"docs/schema/reference/{Path(name).stem}\n" for name in pages
                ) + "```\n"
            )
            result = subprocess.run(
                [sys.executable, "-m", "sphinx", "-W", "--keep-going", "-b", "html",
                 str(source), str(root / "html")],
                capture_output=True, text=True, check=False,
            )
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertNotIn("WARNING", result.stdout + result.stderr)
            vm_html = (root / "html/docs/schema/reference/definitions.html").read_text()
            self.assertIn('href="#schema-text"', vm_html)
            self.assertIn('href="#field-vm-image"', vm_html)
            self.assertIn('id="schema-text"', (root / "html/docs/schema/reference/definitions.html").read_text())
            stack = RenderedText((root / "html/docs/schema/reference/stack.html").read_text())
            vm = RenderedText(vm_html)
            for expected in (schema["description"], schema["$comment"]):
                self.assertIn(expected, "".join(stack.text))
            for expected in (schema["$defs"]["vm"]["title"], schema["$defs"]["vm"]["properties"]["image"]["description"]):
                self.assertIn(expected, "".join(vm.text))
            self.assertNotIn("next", stack.tags + vm.tags)
            index_html = (root / "html/docs/schema/reference/index.html").read_text()
            self.assertIn('href="definitions.html#schema-vm"', index_html)

    def test_every_direct_public_property_has_a_field_anchor(self):
        rendered = reference.load_reference()
        schema = rendered.schema
        pages = rendered.render()
        definitions = [("stack", schema, "stack")] + [
            (name, node, rendered.locations[name]) for name, node in schema["$defs"].items()
        ]
        for name, node, group in definitions:
            for key in node.get("properties", {}):
                with self.subTest(definition=name, property=key):
                    self.assertIn(f"(field-{reference.slug(name)}-{reference.slug(key)})=", pages[group + ".md"])

    def test_real_probe_allof_constraints_and_examples_survive(self):
        rendered = reference.load_reference()
        schema = rendered.schema
        pages = rendered.render()
        blocks = yaml_blocks(pages["probes.md"])
        for name, node in schema["$defs"].items():
            if name.startswith("probe") and "allOf" in node:
                self.assertTrue(any(isinstance(block, dict) and block.get("allOf") == node["allOf"] for block in blocks), name)

    def test_output_is_deterministic_without_mutating_schema(self):
        schema = fixture()
        before = copy.deepcopy(schema)
        first = reference.Reference(schema).render()
        second = reference.Reference(schema).render()
        self.assertEqual(first, second)
        self.assertEqual(schema, before)

    def test_stale_check_detects_missing_changed_and_obsolete_generated_pages(self):
        pages = reference.Reference(fixture()).render()
        with tempfile.TemporaryDirectory() as temporary:
            output = Path(temporary) / "reference"
            with self.assertRaisesRegex(ValueError, "stale"):
                reference.write_reference(pages, output, check=True)
            self.assertFalse(output.exists())
            reference.write_reference(pages, output)
            reference.write_reference(pages, output, check=True)
            (output / "definitions.md").write_text(pages["definitions.md"] + "stale\n")
            with self.assertRaisesRegex(ValueError, "definitions.md"):
                reference.write_reference(pages, output, check=True)
            reference.write_reference(pages, output)
            (output / "obsolete.md").write_text(reference.HEADER)
            with self.assertRaisesRegex(ValueError, "obsolete.md"):
                reference.write_reference(pages, output, check=True)
            (output / "notes.md").write_text("Handwritten notes.\n")
            reference.write_reference(pages, output)
            self.assertFalse((output / "obsolete.md").exists())
            self.assertTrue((output / "notes.md").exists())
            reference.write_reference(pages, output, check=True)

    def test_missing_or_external_refs_fail_with_the_reference(self):
        for ref in ("#/$defs/missing", "https://example.org/schema.json"):
            schema = fixture()
            schema["properties"]["bad"] = {"$ref": ref}
            with self.subTest(ref=ref), self.assertRaisesRegex(ValueError, re.escape(ref)):
                reference.Reference(schema)

    def test_loader_rejects_duplicate_and_non_json_keys(self):
        with tempfile.TemporaryDirectory() as temporary:
            source = Path(temporary) / "schema.yaml"
            for text in ("$defs: {}\ntype: object\ntype: string\n", "$defs: {}\n42: invalid\n"):
                source.write_text(text)
                with self.subTest(text=text), self.assertRaises(ValueError):
                    reference.load_schema(source)


class FieldExampleTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.reference = reference.load_reference()
        cls.schema = cls.reference.schema
        cls.pages = cls.reference.render()

    def example(self, name, key):
        return self.reference.examples.cache[name, key]

    def test_every_field_has_a_valid_commented_example_at_its_documented_path(self):
        definitions = [("stack", self.schema, "stack", {"$"})] + [
            (name, node, self.reference.locations[name], self.reference.paths[name])
            for name, node in self.schema["$defs"].items()
        ]
        for name, node, group, paths in definitions:
            for key in node.get("properties", {}):
                with self.subTest(definition=name, field=key):
                    section = self.pages[group + ".md"].split(
                        f"(field-{reference.slug(name)}-{reference.slug(key)})=", 1
                    )[1]
                    match = re.search(r"\*\*YAML example:\*\*\n\n(`{3,})yaml\n(.*?)\n\1", section, re.S)
                    self.assertIsNotNone(match)
                    text = match[2]
                    document = yaml.safe_load(text)
                    expected, target, comment = self.example(name, key)
                    self.assertEqual(document, expected)
                    self.assertIn("# ", text)
                    self.assertIn("**JSON Schema:**", section)
                    detail = yaml_blocks(section)[1]
                    field_schema = node["properties"][key]
                    expected_detail = {name: value for name, value in field_schema.items()
                                       if name not in {"description", "title"}} if isinstance(field_schema, dict) else field_schema
                    self.assertEqual(detail, expected_detail)
                    self.assertEqual(target[-1], key)
                    self.assertTrue(any(target[:-1] in reference.matching_paths(document, path) for path in paths))
                    Draft202012Validator(self.schema).validate(document)
                    self.reference.examples.scoped_validator(node).validate(reference.at_path(document, target[:-1]))
                    self.assertLessEqual(len(text.splitlines()), 24, "Keep field examples small")

    def test_conditional_companions_and_scalar_types_are_preserved(self):
        document, target, _ = self.example("publishedPort", "published")
        vm = document["machines"][target[1]]
        self.assertIs(vm["enable_host_egress"], True)
        self.assertIsInstance(vm["ports"], list)
        self.assertIsInstance(reference.at_path(document, target), str)
        self.assertIsInstance(vm["ports"][0]["target"], int)
        self.assertEqual(document["version"], "1.0")

        document, target, _ = self.example("probeGuestAgent", "command")
        self.assertEqual(reference.at_path(document, target[:-1])["provider"], "guest-agent")
        self.assertTrue(reference.at_path(document, target)[0])

        document, target, _ = self.example("vm", "cpus")
        self.assertNotIn("enable_host_egress", document["machines"][target[1]])
        self.assertNotIn("ports", document["machines"][target[1]])

    def test_comments_distinguish_allowed_values_from_examples(self):
        self.assertEqual(self.example("vm", "accelerator")[2], 'Allowed: "auto", "kvm", "tcg"')
        self.assertEqual(self.example("publishedPort", "protocol")[2], 'Allowed: "tcp"')
        self.assertEqual(self.example("vm", "hugetlb_backed")[2], 'Allowed: false, true')
        self.assertIn('"500ms"', self.example("probeTiming", "timeout")[2])
        self.assertIn("2", self.example("vm", "cpus")[2])
        self.assertIn("4", self.example("vm", "cpus")[2])

    def test_examples_are_deterministic_and_do_not_mutate_inputs(self):
        schema = fixture()
        schema["$defs"]["vm"]["properties"]["image"]["examples"] = ["ab", "demo/image:1"]
        documents = [{"machines": {"_node": {"image": "demo/image:1", "build": "./image", "enabled": True, "mode": "fast"}}}]
        schema["examples"] = documents
        before = copy.deepcopy(schema)
        first = reference.Reference(schema, field_examples=True).render()
        second = reference.Reference(schema, field_examples=True).render()
        self.assertEqual(first, second)
        self.assertEqual(schema, before)
        self.assertNotIn('# Examples: "ab"', first["definitions.md"])
        mode_example = first["definitions.md"].split("(field-vm-mode)=", 1)[1]
        self.assertIn("enabled: true", mode_example)

    def test_missing_or_invalid_examples_fail_instead_of_silently_omitting_fields(self):
        schema = fixture()
        schema["examples"] = [{"machines": {"_node": {"enabled": True, "private": "do-not-echo"}}}]
        with self.assertRaisesRegex(ValueError, "invalid reference example document 1") as context:
            reference.Reference(schema, field_examples=True)
        self.assertEqual(str(context.exception), 'invalid reference example document 1: anyOf failed at ["machines", "_node"]')
        self.assertIsNotNone(context.exception.__cause__)
        schema["examples"] = [{"machines": {"_node": {"image": "demo/image:1"}}}]
        with self.assertRaisesRegex(ValueError, "no valid YAML example for vm.build"):
            reference.Reference(schema, field_examples=True).render()

    def test_array_indices_are_preserved_when_selecting_a_later_item(self):
        schema = {"$defs": {}, "type": "object", "properties": {"rows": {"type": "array"}}}
        document = {"rows": [{"id": "first"}, {"id": "second", "unused": True}]}
        schema["examples"] = [document]
        examples = reference.Reference(schema, field_examples=True).examples
        reduced = examples.minimize(document, ("rows", 1, "id"), Draft202012Validator({"type": "object"}))
        self.assertEqual(reduced, {"rows": [{}, {"id": "second"}]})


if __name__ == "__main__":
    unittest.main()

# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

"""Contract tests for the stack schema, not the vmctl runtime parser.

Run from the repository root:
    just sphinx-test

This builds the ignored JSON bundle before running the documentation tests.
"""

import copy
import json
import re
import unittest
from pathlib import Path

import yaml
from jsonschema import Draft202012Validator
from referencing import Registry, Resource


DOCS = Path(__file__).resolve().parents[1]
SCHEMA = DOCS.parent / "schema" / "vm.schema.json"
SOURCES = DOCS.parent / "schema" / "source"


class UniqueKeyLoader(yaml.SafeLoader):
    """Avoid silently losing part of the schema or its documented examples."""

    def construct_mapping(self, node, deep=False):
        self.flatten_mapping(node)
        result = {}
        for key_node, value_node in node.value:
            key = self.construct_object(key_node, deep=deep)
            if not isinstance(key, str):
                raise yaml.constructor.ConstructorError(
                    "while reading a JSON-compatible mapping",
                    node.start_mark,
                    "mapping keys must be strings",
                    key_node.start_mark,
                )
            if key in result:
                raise yaml.constructor.ConstructorError(
                    "while reading a mapping",
                    node.start_mark,
                    f"duplicate key: {key}",
                    key_node.start_mark,
                )
            result[key] = self.construct_object(value_node, deep=deep)
        return result


def load_yaml(text):
    value = yaml.load(text, Loader=UniqueKeyLoader)
    # YAML can represent dates, infinities, sets, and recursive aliases that
    # cannot be passed to a JSON Schema validator as a JSON document.
    json.dumps(value, allow_nan=False)
    return value


def schema_nodes(schema, path=()):
    """Visit schemas, excluding data contained in examples/default annotations."""
    if not isinstance(schema, dict):
        return
    yield path, schema
    for keyword in ("$defs", "properties", "patternProperties", "dependentSchemas"):
        for name, child in schema.get(keyword, {}).items():
            yield from schema_nodes(child, path + (keyword, name))
    for keyword in (
        "items",
        "contains",
        "additionalProperties",
        "unevaluatedProperties",
        "propertyNames",
        "not",
        "if",
        "then",
        "else",
    ):
        if keyword in schema:
            yield from schema_nodes(schema[keyword], path + (keyword,))
    for keyword in ("allOf", "anyOf", "oneOf", "prefixItems"):
        for index, child in enumerate(schema.get(keyword, [])):
            yield from schema_nodes(child, path + (keyword, index))


class SchemaContractTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.schema = load_yaml(SCHEMA.read_text())
        cls.validator = Draft202012Validator(cls.schema)
        registry = Registry().with_resources(
            (path.as_uri(), Resource.from_contents(load_yaml(path.read_text())))
            for path in sorted(SOURCES.glob("*.yaml"))
        )
        cls.source_validator = Draft202012Validator(
            {"$ref": (SOURCES / "stack.yaml").as_uri()}, registry=registry
        )

    def assertValid(self, document):
        for name, validator in (("bundle", self.validator), ("sources", self.source_validator)):
            with self.subTest(schema=name):
                errors = list(validator.iter_errors(document))
                self.assertFalse(
                    errors,
                    "\n".join(f"{list(error.absolute_path)}: {error.message}" for error in errors),
                )

    def assertInvalid(self, document):
        for name, validator in (("bundle", self.validator), ("sources", self.source_validator)):
            with self.subTest(schema=name):
                self.assertTrue(list(validator.iter_errors(document)))

    def stack(self, **vm_fields):
        return {
            "version": "1.0",
            "name": "_lab",
            "machines": {"_worker": {"image": "demo/worker:latest", **vm_fields}},
        }

    def resolve_ref(self, ref):
        self.assertTrue(ref.startswith("#/"), f"Schema must remain self-contained: {ref}")
        node = self.schema
        for part in ref[2:].split("/"):
            node = node[part.replace("~1", "/").replace("~0", "~")]
        return node

    def description(self, node, seen=()):
        if node.get("description", "").strip():
            return node["description"]
        ref = node.get("$ref")
        if ref and ref not in seen:
            return self.description(self.resolve_ref(ref), seen + (ref,))
        return ""

    def test_schema_is_valid_2020_12_and_self_contained(self):
        self.assertEqual(self.schema["$schema"], "https://json-schema.org/draft/2020-12/schema")
        Draft202012Validator.check_schema(self.schema)
        for path, node in schema_nodes(self.schema):
            with self.subTest(path=path):
                if "$ref" in node:
                    self.resolve_ref(node["$ref"])

    def test_properties_and_collection_entries_have_help(self):
        checked = 0
        for path, node in schema_nodes(self.schema):
            # Conditions may repeat property constraints; their public
            # descriptions belong to the surrounding object definition.
            if any(keyword in path for keyword in ("if", "then", "else", "not")):
                continue
            public_property = len(path) >= 2 and path[-2] == "properties"
            collection_value = bool(path) and (
                path[-1] in ("items", "additionalProperties")
                or (len(path) >= 2 and path[-2] == "patternProperties")
            )
            if public_property or collection_value:
                with self.subTest(path=path):
                    self.assertTrue(self.description(node), "Missing property/item help")
                checked += 1
        self.assertGreater(checked, 0)

    def test_documented_defaults_and_examples_validate_in_their_scope(self):
        for path, node in schema_nodes(self.schema):
            scoped = Draft202012Validator(
                {
                    "$schema": self.schema["$schema"],
                    "$defs": self.schema.get("$defs", {}),
                    "allOf": [node],
                }
            )
            examples = [("example", value) for value in node.get("examples", [])]
            if "default" in node:
                examples.append(("default", node["default"]))
            for kind, value in examples:
                with self.subTest(path=path, annotation=kind, value=value):
                    errors = list(scoped.iter_errors(value))
                    self.assertFalse(errors, "\n".join(error.message for error in errors))

    def test_complete_schema_examples(self):
        text = (DOCS / "schema" / "index.md").read_text()
        examples = re.findall(r"```yaml\n(.*?)\n```", text, re.S)
        self.assertTrue(examples)
        for index, example in enumerate(examples):
            with self.subTest(example=index):
                self.assertValid(load_yaml(example))

    def test_downloaded_examples_match_the_schema_and_documentation(self):
        text = (DOCS / "schema" / "examples" / "index.md").read_text()
        documented = [load_yaml(example) for example in re.findall(r"```yaml\n(.*?)\n```", text, re.S)]
        self.assertEqual(documented, self.schema["examples"])
        for index, expected in enumerate(self.schema["examples"], 1):
            filename = f"example-{index}.yaml"
            with self.subTest(example=filename):
                document = load_yaml((DOCS / "schema" / "examples" / filename).read_text())
                self.assertValid(document)
                self.assertEqual(document, expected)

    def test_format_version_requires_the_1_0_string(self):
        self.assertValid(self.stack())
        for version in ("<next>", "0.6", "1.0.0", "3.9", 1.0, 1, 0.6, None):
            with self.subTest(version=version):
                document = self.stack()
                document["version"] = version
                self.assertInvalid(document)
        document = self.stack()
        del document["version"]
        self.assertInvalid(document)

    def test_device_only_topology_is_valid(self):
        self.assertValid(
            {
                "version": "1.0",
                "networks": {"_left": {}, "_right": {}},
                "devices": {
                    "_switch": {
                        "image": "registry.example/devices/switch:1",
                        "ports": {
                            "swp1": {"network": "_left"},
                            "swp2": {"network": "_right"},
                        },
                    }
                },
            }
        )

    def test_stack_requires_at_least_one_resource(self):
        self.assertInvalid({"version": "1.0"})
        self.assertInvalid({"version": "1.0", "machines": {}, "x-metadata": {"owner": "team"}})
        self.assertValid({"version": "1.0", "networks": {"_lan": {}}})

    def test_machines_replaces_the_vms_parent_without_an_alias(self):
        document = self.stack()
        self.assertValid(document)
        legacy = copy.deepcopy(document)
        legacy["vms"] = legacy.pop("machines")
        self.assertInvalid(legacy)
        both = copy.deepcopy(document)
        both["vms"] = copy.deepcopy(both["machines"])
        self.assertInvalid(both)
        document["machines"] = [{"image": "demo/worker:latest"}]
        self.assertInvalid(document)

    def test_power_control_target_replaces_power_target_without_an_alias(self):
        self.assertValid(self.stack())
        document = self.stack(power_control_target="_node")
        document["machines"]["_node"] = {"image": "demo/node:latest"}
        self.assertValid(document)
        legacy = copy.deepcopy(document)
        machine = legacy["machines"]["_worker"]
        machine["power_target"] = machine.pop("power_control_target")
        self.assertInvalid(legacy)
        both = copy.deepcopy(document)
        both["machines"]["_worker"]["power_target"] = "_node"
        self.assertInvalid(both)
        for value in (None, True, 1, "", " \t\n", {}, ["_node"]):
            with self.subTest(value=value):
                invalid = copy.deepcopy(document)
                invalid["machines"]["_worker"]["power_control_target"] = value
                self.assertInvalid(invalid)

    def test_metadata_accepts_nested_user_data_without_reserved_payload_keys(self):
        data = {
            "env": {"parameters": [None, True, 42, 1.5, "${LITERAL}"]},
            "image": "a user-defined annotation",
            "x-metdata": {"arbitrary": "inside metadata"},
        }
        document = self.stack(**{"x-metadata": data})
        document["x-metadata"] = data
        self.assertValid(document)
        self.assertEqual(document["x-metadata"]["env"]["parameters"][-1], "${LITERAL}")

    def test_metadata_is_an_object_and_does_not_open_operational_fields(self):
        for value in (None, "note", ["note"], True):
            with self.subTest(value=value):
                self.assertInvalid(self.stack(**{"x-metadata": value}))
        for field in ("x-metdata", "x-custom", "imag", "env", "publish"):
            with self.subTest(field=field):
                self.assertInvalid(self.stack(**{field: {}}))
        document = self.stack()
        document["images"] = {}
        self.assertInvalid(document)

    def test_metadata_is_supported_on_nested_configuration_objects(self):
        metadata = {"_owner": "team", "_notes": ["literal", None]}
        document = self.stack(
            build={"context": "./image", "x-metadata": metadata},
            nics={"_lan": {"network": "_lan", "x-metadata": metadata}},
            volumes={"_data": {"source": "_data", "x-metadata": metadata}},
            devices={
                "_gpu": {
                    "device": {"image": "registry.example/devices/gpu:1", "x-metadata": metadata},
                    "port": "pci0",
                    "x-metadata": metadata,
                }
            },
            depends_on={"_db": {"condition": "service_started", "x-metadata": metadata}},
            enable_host_egress=True,
            ports=[{"target": 8080, "published": "8080", "x-metadata": metadata}],
        )
        document["networks"] = {
            "_lan": {
                "bind": {"interface": "eth0", "x-metadata": metadata},
                "options": {"forward-lldp": False, "x-metadata": metadata},
                "x-metadata": metadata,
            }
        }
        document["volumes"] = {"_data": {"size": "4GiB", "x-metadata": metadata}}
        document["devices"] = {
            "_switch": {
                "image": "registry.example/devices/switch:1",
                "ports": {"swp1": {"network": "_lan", "x-metadata": metadata}},
                "x-metadata": metadata,
            }
        }
        self.assertValid(document)

    def test_user_names_are_not_confused_with_schema_fields(self):
        for name in ("env", "parameters", "image", "x-metadata", "vms", "machines"):
            with self.subTest(name=name):
                self.assertValid(
                    {"version": "1.0", "machines": {name: {"image": "demo/worker:latest"}}}
                )
        self.assertInvalid(
            {"version": "1.0", "machines": {"x-metadata": {"owner": "team"}}}
        )

    def test_local_name_rules_cover_stack_resources_and_attachments(self):
        def documents(name):
            yield {**self.stack(), "name": name}
            for field, entry in (
                ("networks", {}), ("volumes", {"size": "4GiB"}),
                ("devices", {"image": "registry.example/devices/gpu:1"}),
                ("machines", {"image": "demo/host:latest"}),
            ):
                yield {"version": "1.0", field: {name: entry}}
            for field, entry in (
                ("nics", {"network": "_lan"}), ("volumes", {"source": "_data"}),
                ("devices", {"source": "_gpu", "port": "pci0"}),
                ("depends_on", {"condition": "service_started"}),
            ):
                yield self.stack(**{field: {name: entry}})

        for name in ("a", "_", "_client", "data-disk", "rack.1", "9", "UPPER", "x-metadata"):
            for document in documents(name):
                with self.subTest(name=name, document=document):
                    self.assertValid(document)
        for name in ("", " ", "has space", "a/b", ".hidden", "-leading", "caf\u00e9",
                     "name\n", "name\r", "name\t", "name\0", "a:b", "a\\b"):
            for document in documents(name):
                with self.subTest(name=name, document=document):
                    self.assertInvalid(document)

    def test_local_name_rules_cover_resource_references(self):
        def documents(name):
            yield self.stack(nics={"_port": {"network": name}})
            yield self.stack(volumes={"_disk": {"source": name}})
            yield self.stack(devices={"_gpu": {"source": name, "port": "pci0"}})
            yield self.stack(devices={"_gpu": {"source": "_gpu", "port": "pci0", "network": name}})
            yield self.stack(power_control_target=name)
            yield {"version": "1.0", "devices": {"_switch": {
                "image": "registry.example/devices/switch:1", "ports": {"swp1": {"network": name}},
            }}}

        for name in ("_client", "data-disk", "rack.1", "9"):
            for document in documents(name):
                with self.subTest(name=name, document=document):
                    self.assertValid(document)
        for name in ("has space", "a/b", ".hidden", "-leading", "caf\u00e9", "name\n"):
            for document in documents(name):
                with self.subTest(name=name, document=document):
                    self.assertInvalid(document)
        # Only a native device uplink permits an empty reference to mean no uplink.
        self.assertValid(self.stack(devices={"_gpu": {"source": "_gpu", "port": "pci0", "network": ""}}))
        self.assertInvalid(self.stack(nics={"_port": {"network": ""}}))

    def test_owned_network_names_use_local_rules_and_external_names_keep_their_own(self):
        for name in ("_lan", "rack.1", "data-net"):
            self.assertValid({"version": "1.0", "networks": {"_lan": {"name": name}}})
        for name in ("shared network", "tenant/network", ".hidden", "-leading", "caf\u00e9", "name\n"):
            for settings in ({}, {"external": False}):
                with self.subTest(name=name, settings=settings):
                    self.assertInvalid({"version": "1.0", "networks": {"_lan": {"name": name, **settings}}})
            self.assertValid({"version": "1.0", "networks": {"_lan": {"external": True, "name": name}}})

    def test_local_name_rules_do_not_restrict_metadata_or_package_parameters(self):
        metadata = {"owner/team": {"has space": True, "<<": "literal metadata", "caf\u00e9": None}}
        self.assertValid(self.stack(**{
            "x-metadata": metadata,
            "devices": {"_gpu": {"port": "pci0", "device": {
                "image": "registry.example/devices/gpu:1",
                "parameters": {"package/setting": "value", "package setting": "value"},
            }}},
        }))

    def test_nics_preserve_omission_empty_and_explicit_connections(self):
        self.assertValid(self.stack())
        self.assertValid(self.stack(nics={}))
        self.assertValid(self.stack(nics={"_port": {"network": "_lan"}}))
        for nics in (None, [], "default", False):
            with self.subTest(nics=nics):
                self.assertInvalid(self.stack(nics=nics))

    def test_named_attachment_maps_reject_positional_lists(self):
        for field, entry in (
            ("nics", {"network": "_lan"}),
            ("volumes", {"source": "_data"}),
            ("devices", {"source": "_gpu", "port": "pci0"}),
        ):
            with self.subTest(field=field):
                self.assertValid(self.stack(**{field: {"_attachment": entry}}))
                self.assertInvalid(self.stack(**{field: [entry]}))

    def test_device_binding_requires_exactly_one_source_or_inline_definition(self):
        named = {"source": "_gpu", "port": "pci0"}
        inline = {"device": {"image": "registry.example/devices/gpu:1"}, "port": "pci0"}
        self.assertValid(self.stack(devices={"_gpu": named}))
        self.assertValid(self.stack(devices={"_gpu": inline}))
        for binding in (
            {"port": "pci0"},
            {**inline, "source": "_gpu"},
            {"source": "_gpu"},
            {**named, "parameters": {"profile": "small"}},
            {"device": {"image": "registry.example/devices/gpu:1", "port": "pci0"}},
        ):
            with self.subTest(binding=binding):
                self.assertInvalid(self.stack(devices={"_gpu": binding}))

    def test_device_definition_rules_apply_to_root_and_inline_devices(self):
        for definition in (
            {},
            {"image": "registry.example/devices/gpu:1", "build": "./gpu"},
            {"image": " "},
            {"build": ""},
            {"image": "registry.example/devices/gpu:1", "parameters": {"count": 2}},
        ):
            with self.subTest(definition=definition):
                top_level = self.stack()
                top_level["devices"] = {"_gpu": definition}
                self.assertInvalid(top_level)
                self.assertInvalid(
                    self.stack(devices={"_gpu": {"device": definition, "port": "pci0"}})
                )
        self.assertValid(
            self.stack(devices={"_gpu": {"device": {"build": "./gpu"}, "port": "pci0"}})
        )

    def test_vm_build_is_separate_from_image_and_requires_context(self):
        self.assertValid(self.stack(build={"context": "./image", "args": {"RELEASE": "1"}}))
        for build in ({}, {"context": " "}, {"path": "./image"}, {"context": "./image", "args": {"RELEASE": 1}}):
            with self.subTest(build=build):
                self.assertInvalid(self.stack(build=build))
        self.assertInvalid(self.stack(image={"tag": "demo/worker", "build": {"path": "./image"}}))

    def test_environment_literal_strings_keep_types_and_limits(self):
        self.assertValid(self.stack(environment={
            "MODE": "", "TOKEN": "${UNCHANGED}", "FLAG": "true", "LINES": "one\ntwo\n",
        }))
        for value in (None, True, 1, "has\0nul", "has\rreturn", {"value": "test"},
                      {"valueFrom": {"env": "HOST"}}):
            with self.subTest(value=value):
                self.assertInvalid(self.stack(environment={"MODE": value}))
        self.assertInvalid(self.stack(environment={"not-a-variable": "x"}))
        self.assertInvalid(self.stack(environment={f"VAR_{index}": "x" for index in range(257)}))

    def test_environment_imports_accept_explicit_sources_and_metadata(self):
        for source in ("LAB_REGION", "_REGION", "LAB.REGION"):
            with self.subTest(source=source):
                self.assertValid(self.stack(environment={
                    "MODE": "testing", "REGION": {"value_from": {"env": source}},
                }))
        self.assertValid(self.stack(environment={"REGION": {
            "value_from": {"env": "LAB_REGION", "x-metadata": {"name": 42, "notes": [None, True]}},
            "x-metadata": {"value_from": "literal metadata", "owner/team": "test"},
        }}))

    def test_environment_imports_require_exact_source_shape(self):
        invalid = (
            {}, {"x-metadata": {"env": "LAB_REGION"}}, {"env": "LAB_REGION"},
            {"value_from": None}, {"value_from": "LAB_REGION"}, {"value_from": []},
            {"value_from": {}}, {"value_from": {"x-metadata": {"env": "LAB_REGION"}}},
            {"value_from": {"env": ""}}, {"value_from": {"env": " \t\n"}},
            {"value_from": {"env": None}}, {"value_from": {"env": True}},
            {"value_from": {"env": 42}}, {"value_from": {"env": ["LAB_REGION"]}},
            {"value_from": {"env": {"name": "LAB_REGION"}}},
            {"value_from": {"file": "region.txt"}},
            {"value_from": {"env": "LAB_REGION", "file": "region.txt"}},
            {"value_from": {"env": "LAB_REGION", "x-metadata": []}},
            {"value_from": {"env": "LAB_REGION"}, "x-metadata": "notes"},
            {"value_from": {"env": "LAB_REGION"}, "value": "literal"},
            {"value_from": {"env": "LAB_REGION"}, "default": "fallback"},
            {"valueFrom": {"env": "LAB_REGION"}},
        )
        for value in invalid:
            with self.subTest(value=value):
                self.assertInvalid(self.stack(environment={"REGION": value}))

    def test_environment_imports_share_variable_name_and_count_limits(self):
        imported = {"value_from": {"env": "LAB_REGION"}}
        self.assertInvalid(self.stack(environment={"not-a-variable": imported}))
        environment = {f"VAR_{index}": imported for index in range(256)}
        self.assertValid(self.stack(environment=environment))
        environment["ONE_TOO_MANY"] = "literal"
        self.assertInvalid(self.stack(environment=environment))

    def test_enable_host_egress_replaces_allow_egress_without_an_alias(self):
        self.assertValid(self.stack())
        for enabled in (True, False):
            with self.subTest(enabled=enabled):
                self.assertValid(self.stack(enable_host_egress=enabled, nics={}))
                self.assertInvalid(self.stack(allow_egress=enabled))
                self.assertInvalid(self.stack(enable_host_egress=enabled, allow_egress=enabled))
        for value in (None, 0, 1, "true", "false", {}, []):
            with self.subTest(value=value):
                self.assertInvalid(self.stack(enable_host_egress=value))
        self.assertIs(self.schema["$defs"]["vm"]["properties"]["enable_host_egress"]["default"], False)

    def test_ports_require_egress_and_preserve_explicit_types_and_limits(self):
        port = {"target": 8080, "published": "8080", "host_ip": "127.0.0.1", "protocol": "tcp"}
        self.assertValid(self.stack(enable_host_egress=True, ports=[port]))
        self.assertValid(self.stack(ports=[]))
        self.assertInvalid(self.stack(ports=[port]))
        self.assertInvalid(self.stack(enable_host_egress=False, ports=[port]))
        changes = (
            {"target": 0}, {"target": 65536}, {"target": 8.5}, {"target": True},
            {"published": 8080}, {"published": "0"}, {"published": "65536"},
            {"published": "8080-8090"}, {"published": "8080\n"},
            {"protocol": "udp"}, {"host_ip": "0.0.0.0"},
        )
        for change in changes:
            with self.subTest(change=change):
                self.assertInvalid(self.stack(enable_host_egress=True, ports=[{**port, **change}]))
        for missing in ("target", "published"):
            incomplete = {key: value for key, value in port.items() if key != missing}
            self.assertInvalid(self.stack(enable_host_egress=True, ports=[incomplete]))

    def test_networks_reject_mtu(self):
        for network in ({}, {"external": False}, {"external": True, "name": "shared"}):
            with self.subTest(network=network):
                self.assertValid({"version": "1.0", "networks": {"_lan": network}})
                for mtu in (1500, 9000):
                    with self.subTest(mtu=mtu):
                        self.assertInvalid({
                            "version": "1.0",
                            "networks": {"_lan": {**network, "mtu": mtu}},
                        })

    def test_network_bind_replaces_link_without_an_alias(self):
        binding = {"interface": "eth1", "x-metadata": {"_purpose": "uplink"}}
        self.assertValid({"version": "1.0", "networks": {"_lan": {"bind": binding}}})
        for network in (
            {"link": binding},
            {"bind": binding, "link": binding},
            {"bind": {}},
            {"bind": "eth1"},
            {"bind": [binding]},
            {"bind": {"interface": ""}},
            {"bind": {"interface": "a" * 16}},
            {"external": True, "name": "shared", "bind": binding},
        ):
            with self.subTest(network=network):
                self.assertInvalid({"version": "1.0", "networks": {"_lan": network}})

    def test_external_networks_allow_metadata_but_reject_creation_settings(self):
        network = {"external": True, "name": "shared", "x-metadata": {"owner": "team"}}
        self.assertValid({"version": "1.0", "networks": {"_lan": network}})
        self.assertInvalid({"version": "1.0", "networks": {"_lan": {"external": True}}})
        for change in ({"bind": {"interface": "eth0"}}, {"options": {}}):
            with self.subTest(change=change):
                self.assertInvalid({"version": "1.0", "networks": {"_lan": {**network, **change}}})

    def test_volume_capacity_and_mount_distinction(self):
        for size in ("1KiB", "4GiB", "2TiB"):
            self.assertValid({"version": "1.0", "volumes": {"_data": {"size": size}}})
        for size in ("0GiB", "-1GiB", "1.5GiB", "4GB", "4GiB\n", 4096):
            with self.subTest(size=size):
                self.assertInvalid({"version": "1.0", "volumes": {"_data": {"size": size}}})
        self.assertInvalid(self.stack(volumes={"_data": {"source": "_data", "target": "/data"}}))

    def test_only_defined_dependency_condition_is_accepted(self):
        self.assertValid(self.stack(depends_on={"_db": {"condition": "service_started"}}))
        for entry in ({}, {"condition": "ready"}, {"condition": "service_healthy"}):
            with self.subTest(entry=entry):
                self.assertInvalid(self.stack(depends_on={"_db": entry}))
        self.assertInvalid(self.stack(depends_on=["_db"]))

    def test_integer_hardware_counts_are_not_coerced(self):
        self.assertValid(self.stack(cpus=2, memory_mib=1024))
        for field in ("cpus", "memory_mib"):
            for value in (-1, 2.5, "2", True):
                with self.subTest(field=field, value=value):
                    self.assertInvalid(self.stack(**{field: value}))

    def test_complete_value_patterns_do_not_accept_trailing_newlines(self):
        # In ECMAScript and Python regexes, $ can match before a final LF.
        # A pattern describing a complete identifier/value must reject that LF.
        invalid_fields = (
            {"environment": {"MODE\n": "test"}},
            {"build": {"context": "./image", "args": {"RELEASE\n": "1"}}},
            {"devices": {"_gpu": {"source": "_gpu", "port": "pci0\n"}}},
            {"devices": {"_gpu": {"source": "_gpu", "port": "pci0", "pci_address": "0000:03:00.0\n"}}},
            {"ready_timeout": "3s\n"},
            {"probes": {"readiness": {"provider": "ssh", "timeout": "3s\n"}}},
        )
        for fields in invalid_fields:
            with self.subTest(fields=fields):
                self.assertInvalid(self.stack(**fields))
        for value in ("host\n", "host\r", "host,name", "host\0"):
            with self.subTest(smbios=value):
                self.assertInvalid(self.stack(smbios={"product": value}))

    def test_retained_configuration_objects_accept_metadata_without_weakening_rules(self):
        self.assertValid(
            self.stack(
                smbios={"product": "lab", "x-metadata": {"ticket": None}},
                firmware={"image": "registry.example/firmware:1", "x-metadata": {"owner": "team"}},
            )
        )
        self.assertInvalid(self.stack(smbios={"x-metadata": {"product": "not-an-override"}}))
        self.assertInvalid(self.stack(firmware={"x-metadata": {"image": "not-a-reference"}}))

    def test_tpm_is_optional_and_enabled_by_a_mapping(self):
        self.assertValid(self.stack())
        self.assertValid(self.stack(tpm={}))
        self.assertValid(self.stack(tpm={"x-metadata": {"name": 42, "notes": [None, True]}}))

    def test_tpm_rejects_scalars_lists_and_unknown_settings(self):
        for tpm in (True, False, 1, None, "{}", [], {"version": "2.0"}, {"enabled": True},
                    {"x-metadata": "notes"}):
            with self.subTest(tpm=tpm):
                self.assertInvalid(self.stack(tpm=tpm))

    def test_netboot_protocols_are_a_set_with_http_required(self):
        for protocols in (["http"], ["pxe", "http"], ["http", "pxe"]):
            with self.subTest(protocols=protocols):
                self.assertValid(self.stack(firmware="./firmware.fd", netboot={"protocols": protocols}))
        invalid = ([], ["pxe"], ["tftp"], ["HTTP"], ["http", "tftp"], ["http", "http"],
                   ["pxe", "http", "pxe"], [True], [1], [None], "http", None, {"http": True})
        for protocols in invalid:
            with self.subTest(protocols=protocols):
                self.assertInvalid(self.stack(firmware="./firmware.fd", netboot={"protocols": protocols}))

    def test_netboot_requires_protocols_and_accepts_only_metadata_beside_them(self):
        self.assertValid(self.stack(netboot={
            "protocols": ["pxe", "http"],
            "x-metadata": {"protocols": ["not-an-override"], "notes": {"ticket": None}},
        }))
        for netboot in (None, True, "http", [], {}, {"x-metadata": {"protocols": ["http"]}},
                        {"protocols": ["http"], "order": ["http"]},
                        {"protocols": ["http"], "x-metadata": []}):
            with self.subTest(netboot=netboot):
                self.assertInvalid(self.stack(firmware="./firmware.fd", netboot=netboot))

    def test_netboot_http_only_requires_explicit_firmware(self):
        self.assertValid(self.stack())
        for protocols in (["pxe", "http"], ["http", "pxe"]):
            with self.subTest(protocols=protocols):
                self.assertValid(self.stack(netboot={"protocols": protocols}))
        self.assertInvalid(self.stack(netboot={"protocols": ["http"]}))
        for firmware in ("./firmware.fd", {"image": "registry.example/firmware:1"},
                         {"image": "registry.example/firmware:1", "x-metadata": {"owner": "team"}}):
            with self.subTest(firmware=firmware):
                self.assertValid(self.stack(firmware=firmware, netboot={"protocols": ["http"]}))

    def test_probe_providers_and_metadata_use_the_existing_slot_contract(self):
        self.assertValid(
            self.stack(
                probes={
                    "version": 1,
                    "x-metadata": {"_owner": "team"},
                    "readiness": {
                        "provider": "ssh",
                        "reboots": 1,
                        "timeout": "3s",
                        "x-metadata": {"_reason": "Wait for installation reboot"},
                    },
                    "health": {"provider": "http", "port": 4294967295, "path": "/health"},
                }
            )
        )
        self.assertValid(self.stack(probes={"readiness": "disabled", "health": "disabled"}))
        self.assertValid(
            self.stack(
                probes={
                    "readiness": {
                        "provider": "cloud-init",
                        "success_marker": "BOOT_OK",
                        "failure_marker": "BOOT_FAILED",
                    },
                    "health": {"provider": "guest-agent", "command": ["/usr/bin/true"]},
                }
            )
        )

    def test_probe_provider_and_slot_mismatches_are_rejected(self):
        invalid = (
            {"version": 2},
            {"health": {"provider": "ssh", "reboots": 1}},
            {"health": {"provider": "cloud-init", "success_marker": "OK", "failure_marker": "FAIL"}},
            {"readiness": {"provider": "guest-agent", "command": []}},
            {"readiness": {"provider": "http"}},
            {"readiness": {"provider": "http", "port": 4294967296}},
            {"readiness": {"provider": "http", "port": 8080, "transport": "tcp"}},
            {"readiness": {"provider": "http", "port": 8080, "method": "POST"}},
            {"readiness": {"provider": "http", "port": 8080, "command": ["true"]}},
            {"readiness": {"provider": "ssh", "timeout": "-1s"}},
            {"readiness": {"provider": "ssh", "attempts": 101}},
            {"readiness": {"provider": "ssh", "command": ["bad\0argument"]}},
        )
        for probes in invalid:
            with self.subTest(probes=probes):
                self.assertInvalid(self.stack(probes=probes))

    def test_schema_validation_does_not_mutate_data_or_fill_defaults(self):
        document = self.stack(environment={
            "LITERAL": "${UNCHANGED}", "EMPTY": "",
            "IMPORTED": {"value_from": {"env": "VMCTL_SCHEMA_TEST_UNSET_VARIABLE"}},
        })
        before = copy.deepcopy(document)
        self.assertValid(document)
        self.assertEqual(document, before)

    def test_cross_resource_resolution_is_a_separate_validation_phase(self):
        # JSON Schema validates shapes and local constraints. The planner must
        # resolve these names, detect cycles, and check package/host capabilities.
        self.assertValid(
            self.stack(
                nics={"_lan": {"network": "not-declared"}},
                devices={"_gpu": {"source": "not-declared", "port": "pci0"}},
                depends_on={"not-declared": {"condition": "service_started"}},
            )
        )


if __name__ == "__main__":
    unittest.main()

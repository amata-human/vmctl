// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackschema

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestParseValidTopologyRetainsReferencesAndMetadata(t *testing.T) {
	data, err := os.ReadFile("testdata/topology.yaml")
	if err != nil {
		t.Fatal(err)
	}
	document, err := Parse("vm.yaml", data)
	if err != nil {
		t.Fatal(err)
	}
	machine := document.Value["machines"].(map[string]any)["_worker"].(map[string]any)
	environment := machine["environment"].(map[string]any)
	if environment["LITERAL"] != "${UNEXPANDED}" {
		t.Fatalf("literal changed: %#v", environment["LITERAL"])
	}
	source := environment["REGION"].(map[string]any)["value_from"].(map[string]any)
	if source["env"] != "VMCTL_TEST_UNSET_REGION" || source["x-metadata"].(map[string]any)["name"] != 42 {
		t.Fatalf("source or metadata changed: %#v", source)
	}
	if _, inserted := machine["cpus"]; inserted {
		t.Fatal("schema validation inserted defaults")
	}
	position := document.Location("/machines/_worker/environment/REGION/value_from/env")
	if position.Line != 30 || position.Column != 16 {
		t.Fatalf("source position = %+v", position)
	}
}

func TestParseRejectsUnsupportedYAMLSyntax(t *testing.T) {
	prefix := "version: \"1.0\"\nnetworks: {_lan: {}}\nx-metadata: "
	cases := map[string]string{
		"unused anchor":       prefix + "&meta {}\n",
		"alias":               prefix + "{first: &item {}, second: *item}\n",
		"cyclic alias":        prefix + "&item {recursive: *item}\n",
		"merge without alias": prefix + "{<<: {name: value}}\n",
		"duplicate metadata":  prefix + "{name: one, name: two}\n",
		"duplicate root":      "version: \"1.0\"\nversion: \"1.0\"\nnetworks: {_lan: {}}\n",
		"nonstring key":       prefix + "{42: value}\n",
		"custom tag":          prefix + "!object {}\n",
		"set":                 prefix + "!!set {name: null}\n",
		"timestamp":           prefix + "{date: 2026-01-01}\n",
		"infinity":            prefix + "{number: .inf}\n",
		"nan":                 prefix + "{number: .nan}\n",
		"multiple documents":  "version: \"1.0\"\nnetworks: {_lan: {}}\n---\n{}\n",
		"root sequence":       "[1, 2]\n",
		"empty":               "",
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse("vm.yaml", []byte(data))
			var failure *diagnostic.Error
			if !errors.As(err, &failure) || failure.Code != diagnostic.CodeInvalidInput {
				t.Fatalf("expected structured validation error, got %v", err)
			}
			if !strings.Contains(err.Error(), "source: vm.yaml") {
				t.Fatalf("source missing: %v", err)
			}
		})
	}
}

func TestParsePreservesQuotedMergeKey(t *testing.T) {
	document, err := Parse("vm.yaml", []byte("version: \"1.0\"\nnetworks: {_lan: {}}\nx-metadata: {'<<': literal}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if document.Value["x-metadata"].(map[string]any)["<<"] != "literal" {
		t.Fatal("literal metadata changed")
	}
}

func TestSchemaConstraintsAndDiagnostics(t *testing.T) {
	cases := []struct {
		name, field, fragment string
	}{
		{"integer", "cpus: -1", "must be at least 0"},
		{"type", "enable_host_egress: \"yes\"", "expected boolean; received string"},
		{"unknown", "unsupported: true", "field is not supported"},
		{"enum", "arch: unknown", "expected one of"},
		{"tpm", "tpm: true", "expected object; received boolean"},
		{"netboot", "netboot: {protocols: [pxe]}", "expected http"},
		{"firmware dependency", "netboot: {protocols: [http]}", "/firmware"},
		{"duration", "ready_timeout: 0s", "must match pattern"},
		{"union", "environment: {MODE: {value_from: {env: ''}}}", "/value_from/env"},
		{"closed probe", "probes: {readiness: {provider: ssh, invalid: true}}", "field is not supported"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			input := "version: \"1.0\"\nmachines:\n  _worker:\n    image: demo/worker:latest\n    " + test.field + "\n"
			_, err := Parse("vm.yaml", []byte(input))
			var validation *jsonschema.ValidationError
			if !errors.As(err, &validation) || !strings.Contains(err.Error(), test.fragment) {
				t.Fatalf("unexpected validation diagnostic: %v", err)
			}
		})
	}
}

func TestDiagnosticExactOutputAndWrappedCause(t *testing.T) {
	_, err := Parse("vm.yaml", []byte("version: \"1.0\"\nmachines:\n  _worker:\n    image: demo/worker:latest\n    cpus: -1\n"))
	want := "stack file is invalid\n  source: vm.yaml\n  location: line 5, column 11\n  field: /machines/_worker/cpus\n  problem: must be at least 0"
	if err == nil || err.Error() != want {
		t.Fatalf("diagnostic = %v; want %s", err, want)
	}
	var validation *jsonschema.ValidationError
	if !errors.As(err, &validation) {
		t.Fatal("validator cause was not retained")
	}
}

func TestValidationDoesNotLeakRejectedLiteral(t *testing.T) {
	_, err := Parse("vm.yaml", []byte("version: \"1.0\"\nmachines:\n  _worker:\n    image: demo/worker:latest\n    environment:\n      MODE: \"private-value\\r\"\n"))
	if err == nil || strings.Contains(err.Error(), "private-value") {
		t.Fatalf("unsafe diagnostic: %v", err)
	}
	if !strings.Contains(err.Error(), "/machines/_worker/environment/MODE") {
		t.Fatalf("field missing: %v", err)
	}
}

func TestInvalidPropertyNameIdentifiesTheDeclaration(t *testing.T) {
	_, err := Parse("vm.yaml", []byte("version: \"1.0\"\nmachines:\n  bad/name:\n    image: demo/worker:latest\n"))
	if err == nil || !strings.Contains(err.Error(), "/machines/bad~1name") {
		t.Fatalf("invalid name location missing: %v", err)
	}
}

func TestMalformedYAMLReportsParserLine(t *testing.T) {
	_, err := Parse("vm.yaml", []byte("version: \"1.0\"\nnetworks: {_lan: {}}\nx-metadata:\n  field: *missing\n"))
	if err == nil || !strings.Contains(err.Error(), "anchors and aliases") {
		t.Fatalf("unknown alias diagnostic: %v", err)
	}
	_, err = Parse("vm.yaml", []byte("version: \"1.0\"\nnetworks: {_lan: {}}\nx-metadata:\n  field: [bad\n"))
	if err == nil || !strings.Contains(err.Error(), "location: line 3") {
		t.Fatalf("syntax line missing: %v", err)
	}
}

func TestParseConcurrentDocuments(t *testing.T) {
	data := []byte("version: \"1.0\"\nnetworks: {_lan: {}}\n")
	for index := 0; index < 20; index++ {
		t.Run("independent document", func(t *testing.T) {
			t.Parallel()
			document, err := Parse("vm.yaml", data)
			if err != nil {
				t.Fatal(err)
			}
			document.Value["name"] = "changed-locally"
		})
	}
}

func TestDiagnosticsAreDeterministic(t *testing.T) {
	input := []byte("version: \"1.0\"\nmachines:\n  _worker:\n    image: demo/worker:latest\n    cpus: -1\n    memory_mib: -2\n")
	var first string
	for index := 0; index < 20; index++ {
		_, err := Parse("vm.yaml", input)
		if err == nil {
			t.Fatal("expected errors")
		}
		if index == 0 {
			first = err.Error()
		} else if err.Error() != first {
			t.Fatalf("diagnostic changed: %s", err)
		}
	}
}

func TestSemanticDiagnosticRetainsLocationAndCause(t *testing.T) {
	document, err := Parse("vm.yaml", []byte("version: \"1.0\"\nnetworks: {_lan: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("private-value")
	failure := document.Diagnostic("/networks/_lan/missing", "required resource was not found", cause)
	if !errors.Is(failure, cause) || strings.Contains(failure.Error(), cause.Error()) {
		t.Fatalf("wrapped cause handling: %v", failure)
	}
	if !reflect.DeepEqual(document.Location("/networks/_lan/missing"), document.Location("/networks/_lan")) {
		t.Fatal("missing property should use parent location")
	}
}

func TestEmbeddedSchemaCompilationIsOffline(t *testing.T) {
	for _, reference := range []string{"https://example.invalid/remote.json", "file:///tmp/not-an-embedded-schema.json", "missing.yaml"} {
		sources := fstest.MapFS{"source/stack.yaml": &fstest.MapFile{Data: []byte("$schema: https://json-schema.org/draft/2020-12/schema\n$ref: " + reference + "\n")}}
		if _, err := compileSources(sources); err == nil || !strings.Contains(err.Error(), "not an embedded resource") {
			t.Fatalf("unregistered reference %s: %v", reference, err)
		}
	}
}

func TestMetadataNumbersRoundTripWithoutRounding(t *testing.T) {
	const integer = "184467440737095516170000000000000000001"
	const decimal = "0.123456789012345678901234567890123456789"
	input := "version: \"1.0\"\nnetworks: {_lan: {}}\nx-metadata:\n  integer: " + integer + "\n  decimal: " + decimal + "\n  large: !!float 1e400\n  tiny: !!float 1e-400\n"
	document, err := Parse("vm.yaml", []byte(input))
	if err != nil {
		t.Fatal(err)
	}
	metadata := document.Value["x-metadata"].(map[string]any)
	if metadata["integer"] != json.Number(integer) || metadata["decimal"] != json.Number(decimal) || metadata["large"] != json.Number("1e400") || metadata["tiny"] != json.Number("1e-400") {
		t.Fatalf("numbers were rounded: %#v", metadata)
	}
	encoded, err := document.YAML()
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := Parse("vm.yaml", encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(document.Value, reloaded.Value) {
		t.Fatalf("round trip changed numbers:\n%s", encoded)
	}
}

func TestMalformedExplicitNumericTags(t *testing.T) {
	for _, value := range []string{`!!int ""`, `!!int 1.5`, `!!int 1e3`, `!!float "."`, `!!float "+"`, `!!float ".inf"`, `!!float ".nan"`} {
		if _, err := Parse("vm.yaml", []byte("version: \"1.0\"\nnetworks: {_lan: {}}\nx-metadata: {number: "+value+"}\n")); err == nil {
			t.Fatalf("accepted malformed number %s", value)
		}
	}
}

// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"gopkg.in/yaml.v3"
)

func TestV1NormalizationPreservesNamesMetadataAndReferences(t *testing.T) {
	data, err := os.ReadFile("testdata/format_v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "vm.yaml")
	c, err := decode(source, data)
	if err != nil {
		t.Fatal(err)
	}
	vm := c.VMs["_app"]
	if c.Version != FormatVersionV1 || c.Name != "_lab" || vm.Arch != "x86_64" || vm.Accelerator != "auto" {
		t.Fatalf("normalization failed: %+v", vm)
	}
	if vm.ImageBuild.Path != filepath.Join(filepath.Dir(source), "missing-build-source") {
		t.Fatalf("build context = %q", vm.ImageBuild.Path)
	}
	if got := []string{vm.NICs[0].Name, vm.NICs[1].Name}; !reflect.DeepEqual(got, []string{"_primary", "_secondary"}) {
		t.Fatalf("attachment names = %v", got)
	}
	if vm.NICs[0].IP != "2001:db8::1/64" || vm.NICs[0].MAC != "02:aa:bb:cc:dd:01" || vm.Volumes[0].Name != "_disk" {
		t.Fatalf("NIC/disk normalization = %+v / %+v", vm.NICs, vm.Volumes)
	}
	if vm.TPM == nil || !reflect.DeepEqual(vm.NetbootProtocols(), []string{"http"}) || vm.ReadyTimeout != "30m" {
		t.Fatalf("TPM/netboot/readiness = %+v", vm)
	}
	if vm.Probes.Override.Readiness.Timeout.Duration() != 3*time.Second {
		t.Fatalf("probe timeout = %v", vm.Probes.Override.Readiness.Timeout)
	}
	if vm.Env["REGION"].ValueFrom.Env != "VMCTL_UNSET_TEST_REGION" || *vm.Env["LITERAL"].Value != "${UNCHANGED}" {
		t.Fatalf("environment references changed: %+v", vm.Env)
	}
	if vm.InlineDevices["_gpu"].Config.Parameters["x-metadata"] != "literal-parameter" {
		t.Fatal("user-provided parameter key was mistaken for metadata")
	}
	if c.DeviceDefinitions["_switch"].Ports["swp1"] != "x-metadata" {
		t.Fatal("standalone device wiring was lost")
	}
	if len(c.VMs["_db"].NICs) != 0 || len(c.VMs["_default"].NICs) != 1 || c.VMs["_default"].NICs[0].Name != "" {
		t.Fatal("omitted/empty/default NIC distinction lost")
	}
	normalized, err := Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var output map[string]any
	if err := yaml.Unmarshal(normalized, &output); err != nil {
		t.Fatal(err)
	}
	if _, legacy := output["vms"]; legacy {
		t.Fatal("legacy vms emitted")
	}
	rootMetadata := output["x-metadata"].(map[string]any)
	if rootMetadata["name"] != 42 {
		t.Fatalf("metadata changed: %#v", rootMetadata)
	}
	app := output["machines"].(map[string]any)["_app"].(map[string]any)
	if app["build"].(map[string]any)["context"] != "./missing-build-source" {
		t.Fatal("portable build path lost")
	}
	if _, exists := output["machines"].(map[string]any)["_default"].(map[string]any)["nics"]; exists {
		t.Fatal("implicit NIC was serialized as an explicit attachment")
	}
	if app["environment"].(map[string]any)["REGION"].(map[string]any)["value_from"].(map[string]any)["env"] != "VMCTL_UNSET_TEST_REGION" {
		t.Fatal("host import was resolved")
	}
	roundtrip, err := decode(source, normalized)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Marshal(roundtrip)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(normalized) {
		t.Fatalf("normalized output is unstable:\n%s\n%s", normalized, again)
	}
}

func TestV1NormalizationDoesNotCheckLocalBuildSources(t *testing.T) {
	c, err := decode("/tmp/_lab/vm.yaml", []byte(`version: "1.0"
name: _lab
machines:
  _node:
    build: {context: ./not-present}
    nics: {}
    devices:
      _gpu:
        device: {build: ./also-not-present}
        port: pci0
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.VMs["_node"].Image != "_lab/_node" || c.VMs["_node"].HasExplicitImageReference() {
		t.Fatal("derived image identity is incorrect")
	}
}

func TestV1NICCapacityStaysSeparateFromLegacyTopology(t *testing.T) {
	for _, test := range []struct {
		name, capacity string
		want           int
	}{{"default", "", 8}, {"explicit", "    max_nic_slots: 33\n", 33}} {
		t.Run(test.name, func(t *testing.T) {
			config, err := decode("/tmp/_lab/vm.yaml", []byte("version: \"1.0\"\nname: _lab\nmachines:\n  _node:\n    image: base\n"+test.capacity))
			if err != nil {
				t.Fatal(err)
			}
			if got := config.VMs["_node"].MaxNICSlots; got == nil || *got != test.want {
				t.Fatalf("capacity = %v; want %d", got, test.want)
			}
		})
	}
	_, err := decode("/tmp/_lab/vm.yaml", []byte("version: \"0.7\"\nname: _lab\nvms:\n  _node:\n    image: base\n    max_nic_slots: 8\n"))
	if err == nil || !strings.Contains(err.Error(), "max_nic_slots has been removed") {
		t.Fatalf("legacy capacity field was restored: %v", err)
	}
}

func TestV1DefaultVolumeNameIsNotReservedForThePrimaryDisk(t *testing.T) {
	const data = `version: "1.0"
name: _lab
volumes:
  _data: {size: 1GiB}
machines:
  _node:
    image: base
    volumes:
      default: {source: _data}
`
	config, err := decode("/tmp/_lab/vm.yaml", []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	vm := config.VMs["_node"]
	if len(vm.Volumes) != 1 || vm.Volumes[0].Name != "default" || vm.Volumes[0].Source != "_data" || vm.Disk.Controller != "" {
		t.Fatalf("named data attachment was mistaken for the primary disk: %+v", vm)
	}
	encoded, err := Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	again, err := decode(config.Source, encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.VMs["_node"].Volumes, vm.Volumes) {
		t.Fatal("normalization changed the named default attachment")
	}
}

func TestV1RejectsInvalidSemanticsAtSourceField(t *testing.T) {
	tests := []struct{ name, fields, extra, path string }{
		{"network reference", "    nics: {_port: {network: _missing}}\n", "", "/machines/_node/nics/_port/network"},
		{"volume reference", "    volumes: {_disk: {source: _missing}}\n", "", "/machines/_node/volumes/_disk/source"},
		{"device reference", "    devices: {_gpu: {source: _missing, port: pci0}}\n", "", "/machines/_node/devices/_gpu/source"},
		{"inline port network", "    devices: {_gpu: {device: {build: ./missing, ports: {swp1: {network: _missing}}}, port: pci0}}\n", "", "/machines/_node/devices/_gpu/device/ports/swp1/network"},
		{"dependency reference", "    depends_on: {_missing: {condition: service_started}}\n", "", "/machines/_node/depends_on/_missing"},
		{"self dependency", "    depends_on: {_node: {condition: service_started}}\n", "", "/machines/_node/depends_on/_node"},
		{"power reference", "    power_control_target: _missing\n", "", "/machines/_node/power_control_target"},
		{"IP", "    nics: {_port: {network: _lan, ip: invalid}}\n", "networks: {_lan: {}}\n", "/machines/_node/nics/_port/ip"},
		{"MAC", "    nics: {_port: {network: _lan, mac: '01:00:00:00:00:01'}}\n", "networks: {_lan: {}}\n", "/machines/_node/nics/_port/mac"},
		{"capacity", "    max_nic_slots: 1\n    nics: {_a: {network: _lan}, _b: {network: _lan}}\n", "networks: {_lan: {}}\n", "/machines/_node/max_nic_slots"},
		{"memory merge twice", "    machine_type: virt,mem-merge=off\n    memory_merge: false\n", "", "/machines/_node/memory_merge"},
		{"duration overflow", "    ready_timeout: 999999999999999999999h\n", "", "/machines/_node/ready_timeout"},
		{"duration rounds to zero", "    ready_timeout: 0.0000000001ns\n", "", "/machines/_node/ready_timeout"},
		{"probe limit", "    probes: {readiness: {provider: ssh, timeout: 11m}}\n", "", "/machines/_node/probes/readiness/timeout"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			source := filepath.Join(t.TempDir(), "vm.yaml")
			_, err := decode(source, []byte("version: \"1.0\"\nname: _lab\n"+test.extra+"machines:\n  _node:\n    image: demo/base:latest\n"+test.fields))
			if err == nil {
				t.Fatal("accepted invalid semantics")
			}
			var problem *diagnostic.Error
			if !errors.As(err, &problem) {
				t.Fatalf("not a structured error: %T %v", err, err)
			}
			if !strings.Contains(err.Error(), test.path) || !strings.Contains(err.Error(), source) || !strings.Contains(err.Error(), "line") {
				t.Fatalf("missing source context: %v", err)
			}
		})
	}
}

func TestV1MemoryMerge(t *testing.T) {
	for _, test := range []struct {
		field string
		want  *bool
	}{
		{"", nil},
		{"    memory_merge: true\n", new(true)},
		{"    memory_merge: false\n", new(false)},
	} {
		config, err := decode(filepath.Join(t.TempDir(), "vm.yaml"), []byte("version: \"1.0\"\nname: _lab\nmachines:\n  _node:\n    image: demo/base:latest\n"+test.field))
		if err != nil {
			t.Fatalf("field=%q: %v", test.field, err)
		}
		if got := config.VMs["_node"].MemoryMerge; !reflect.DeepEqual(got, test.want) {
			t.Fatalf("field=%q: memory merge = %v", test.field, got)
		}
	}
	if _, err := decode(filepath.Join(t.TempDir(), "vm.yaml"), []byte("version: \"1.0\"\nname: _lab\nmachines:\n  _node:\n    image: demo/base:latest\n    memory_merge: 1\n")); err == nil {
		t.Fatal("accepted a non-boolean memory_merge")
	}
}

func TestV1RejectsCrossResourceConflicts(t *testing.T) {
	tests := []string{
		`networks: {_a: {bind: {interface: eth0}}, _b: {bind: {interface: eth0}}}`,
		`machines:
  _a: {image: base, enable_host_egress: true, ports: [{published: "8080", target: 80}]}
  _b: {image: base, enable_host_egress: true, ports: [{published: "8080", target: 81}]}`,
		`volumes: {_data: {size: 4GiB}}
machines:
  _a: {image: base, volumes: {_disk: {source: _data}}}
  _b: {image: base, volumes: {_disk: {source: _data}}}`,
		`machines:
  _a: {image: base, depends_on: {_b: {condition: service_started}}}
  _b: {image: base, depends_on: {_a: {condition: service_started}}}`,
		`machines:
  _a: {image: base, power_control_target: _b}
  _b: {image: base, depends_on: {_a: {condition: service_started}}}`,
		`machines:
  _a: {image: base, power_control_target: _target}
  _b: {image: base, power_control_target: _target}
  _target: {image: base}`,
		`devices: {_gpu: {build: ./gpu}}
machines:
  _a: {image: base, devices: {_gpu: {source: _gpu, port: pci0}}}
  _b: {image: base, devices: {_gpu: {source: _gpu, port: pci0}}}`,
		`machines:
  _a: {image: registry.example/base:1, build: {context: ./one}}
  _b: {image: registry.example/base:1, build: {context: ./two}}`,
	}
	for _, body := range tests {
		_, err := decode("/tmp/_lab/vm.yaml", []byte("version: \"1.0\"\nname: _lab\n"+body+"\n"))
		if err == nil {
			t.Fatalf("accepted conflicting stack:\n%s", body)
		}
	}
}

func TestV1DirectoryNameMustBeValidOrExplicit(t *testing.T) {
	_, err := decode("/tmp/invalid name/vm.yaml", []byte("version: \"1.0\"\nnetworks: {_lan: {}}\n"))
	if err == nil || !strings.Contains(err.Error(), "directory-derived stack name") {
		t.Fatalf("error = %v", err)
	}
	if _, err := decode("/tmp/invalid name/vm.yaml", []byte("version: \"1.0\"\nname: _valid\nnetworks: {_lan: {}}\n")); err != nil {
		t.Fatal(err)
	}
}

func TestV1LoadDoesNotWrapDiagnosticsTwice(t *testing.T) {
	path := writeConfig(t, "version: \"1.0\"\nname: _lab\nmachines:\n  _node:\n    image: base\n    nics: {_port: {network: _missing}}\n")
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected missing reference")
	}
	if strings.Count(err.Error(), "source:") != 1 || strings.Count(err.Error(), path) != 1 {
		t.Fatalf("wrapped diagnostic: %v", err)
	}
}

func TestV1SemanticDiagnosticExactOutput(t *testing.T) {
	_, err := decode("/tmp/_lab/vm.yaml", []byte(`version: "1.0"
name: _lab
machines:
  _node:
    image: base
    nics:
      _port:
        network: _missing
`))
	want := "stack file is invalid\n  source: /tmp/_lab/vm.yaml\n  location: line 8, column 18\n  field: /machines/_node/nics/_port/network\n  problem: network \"_missing\" is not declared"
	if err == nil || err.Error() != want {
		t.Fatalf("diagnostic = %v, want %s", err, want)
	}
}

func TestV1ValidatorDiagnosticsPreserveSafeDetailsAndCauses(t *testing.T) {
	const prefix = "version: \"1.0\"\nname: _lab\nmachines:\n  _node:\n    image: base\n"
	tests := []struct {
		name, body, location, field, problem string
	}{
		{
			name:     "equal cloud-init markers",
			body:     "    probes:\n      readiness:\n        provider: cloud-init\n        success_marker: private-marker\n        failure_marker: private-marker\n",
			location: "line 10, column 25", field: "/machines/_node/probes/readiness/failure_marker",
			problem: "failure marker must differ from success_marker",
		},
		{
			name:     "cloud-init marker byte limit",
			body:     "    probes:\n      readiness:\n        provider: cloud-init\n        success_marker: " + strings.Repeat("é", 129) + "\n        failure_marker: FAILED\n",
			location: "line 9, column 25", field: "/machines/_node/probes/readiness/success_marker",
			problem: "marker is 258 UTF-8 bytes; maximum is 256 bytes",
		},
		{
			name:     "PCI function zero",
			body:     "    devices:\n      _gpu:\n        device: {build: ./gpu}\n        port: pci0\n        pci_address: 0000:03:00.1\n",
			location: "line 10, column 22", field: "/machines/_node/devices/_gpu/pci_address",
			problem: "PCI address 0000:03:00.1 requires function zero 0000:03:00.0 on the same bus",
		},
		{
			name:     "duplicate PCI address",
			body:     "    devices:\n      _gpu:\n        device: {build: ./gpu}\n        port: pci0\n        pci_address: 0000:03:00.0\n      _other:\n        device: {build: ./gpu}\n        port: pci0\n        pci_address: 0000:03:00.0\n",
			location: "line 14, column 22", field: "/machines/_node/devices/_other/pci_address",
			problem: "PCI address 0000:03:00.0 is already assigned at /machines/_node/devices/_gpu/pci_address",
		},
		{
			name:     "environment encoded size",
			body:     "    environment:\n      VALUE: " + strings.Repeat("x", 65536) + "\n",
			location: "line 7, column 7", field: "/machines/_node/environment",
			problem: "guest environment is too large; maximum encoded size: 65536 bytes",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := decode("/tmp/_lab/vm.yaml", []byte(prefix+test.body))
			want := "stack file is invalid\n  source: /tmp/_lab/vm.yaml\n  location: " + test.location + "\n  field: " + test.field + "\n  problem: " + test.problem
			if err == nil || err.Error() != want {
				t.Fatalf("diagnostic = %v; want %s", err, want)
			}
			if errors.Unwrap(err) == nil {
				t.Fatal("validator cause was not preserved")
			}
		})
	}
}

func TestV1MetadataNumbersRoundTripWithoutPrecisionLoss(t *testing.T) {
	const text = `version: "1.0"
name: _lab
networks: {_lan: {}}
x-metadata:
  huge: 1234567890123456789012345678901234567890
  decimal: 0.12345678901234567890123456789
`
	c, err := decode("/tmp/_lab/vm.yaml", []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	normalized, err := Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"huge":    json.Number("1234567890123456789012345678901234567890"),
		"decimal": json.Number("0.12345678901234567890123456789"),
	}
	if !reflect.DeepEqual(c.v1Document.Value["x-metadata"], want) {
		t.Fatalf("metadata numbers changed during parsing: %#v", c.v1Document.Value["x-metadata"])
	}
	again, err := decode("/tmp/_lab/vm.yaml", normalized)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.v1Document.Value["x-metadata"], want) {
		t.Fatalf("metadata values or types changed: %s", normalized)
	}
}

func TestV1UnsupportedFieldsAndNumericVersionAreRejected(t *testing.T) {
	for _, body := range []string{
		"version: 1.0\nnetworks: {_lan: {}}\n",
		"version: \"1.0\"\nvms: {_node: {image: base}}\n",
		"version: \"1.0\"\nmachines: {_node: {image: base, allow_egress: true}}\n",
	} {
		if _, err := decode("/tmp/_lab/vm.yaml", []byte(body)); err == nil {
			t.Fatalf("accepted invalid input: %s", body)
		}
	}
}

func TestV1LoadRedactsFormatDetectionErrors(t *testing.T) {
	for _, field := range []string{"environment", "x-metadata"} {
		t.Run(field, func(t *testing.T) {
			path := writeConfig(t, "version: \"1.0\"\nname: demo\nmachines:\n  node:\n    image: base\n    "+field+": {PASSWORD: *private-value}\n")
			_, err := Load(path)
			want := "stack file is invalid\n  source: " + path +
				"\n  location: line 1, column 1\n  field: /\n  problem: YAML anchors and aliases are not supported"
			if err == nil || err.Error() != want {
				t.Fatalf("diagnostic = %v; want %s", err, want)
			}
			var detail *diagnostic.Error
			if !errors.As(err, &detail) || detail.Code != diagnostic.CodeInvalidInput || !detail.CauseSensitive || errors.Unwrap(err) == nil {
				t.Fatalf("diagnostic does not retain a sensitive cause: %v", err)
			}
		})
	}
}

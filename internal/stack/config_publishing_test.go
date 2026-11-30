// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestStackFormatV7NormalizesImagesWithoutBuildSources(t *testing.T) {
	digest := "registry.example/team/prebuilt@sha256:" + strings.Repeat("a", 64)
	path := writeConfig(t, `version: "0.7"
name: demo
vms:
  first:
    image: {tag: registry.example/team/node, build: {path: ./absent, args: {ROLE: worker}}}
  second:
    image: {tag: registry.example/team/node:latest, build: {path: ./absent, args: {ROLE: worker}}}
  inferred:
    image: {build: {path: ./another-absent}}
  local:
    image: team/local:v1
  remote:
    image: registry.example/another/node
  digest:
    image: `+digest+`
`)
	config, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"first": "registry.example/team/node:latest", "second": "registry.example/team/node:latest",
		"inferred": "demo/inferred", "local": "team/local:v1", "remote": "registry.example/another/node:latest", "digest": digest,
	} {
		if got := config.VMs[name].Image; got != want {
			t.Fatalf("VM %s image = %s, want %s", name, got, want)
		}
	}
	builds := config.ImageBuilds()
	if len(builds) != 2 || builds["registry.example/team/node:latest"].Path != filepath.Join(filepath.Dir(path), "absent") {
		t.Fatalf("canonical builds = %#v", builds)
	}
	normalized, err := Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`version: "0.7"`, "tag: registry.example/team/node:latest", "image: registry.example/another/node:latest", "image: " + digest} {
		if !strings.Contains(string(normalized), want) {
			t.Fatalf("normalized config missing %q:\n%s", want, normalized)
		}
	}
	reloaded, err := Load(writeConfig(t, string(normalized)))
	if err != nil || reloaded.VMs["first"].Image != config.VMs["first"].Image {
		t.Fatalf("normalized reload: %#v, %v", reloaded, err)
	}
}

func TestStackFormatV7InferredRegistryShapedNamesStayLocal(t *testing.T) {
	config, err := decode("/work/lab.example/vm.yaml", []byte(`version: "0.7"
vms:
  node:
    image: {build: {path: ./absent}}
`))
	if err != nil {
		t.Fatal(err)
	}
	vm := config.VMs["node"]
	if vm.Image != "lab.example/node" || vm.HasExplicitImageReference() {
		t.Fatalf("inferred image = %#v", vm)
	}
	normalized, err := Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(normalized), "tag:") {
		t.Fatalf("normalization made an inferred name explicit:\n%s", normalized)
	}
	again, err := decode("/another/location/vm.yaml", normalized)
	if err != nil {
		t.Fatal(err)
	}
	vm = again.VMs["node"]
	if vm.Image != "lab.example/node" || vm.HasExplicitImageReference() {
		t.Fatalf("round-trip changed inferred image semantics: %#v", vm)
	}
}

func TestStackFormatV7RetainsSchemaChecksWithoutBuildSources(t *testing.T) {
	digest := "registry.example/team/node@sha256:" + strings.Repeat("a", 64)
	for _, test := range []struct{ name, image, problem string }{
		{"missing path", "{build: {}}", "stack image build path is invalid"},
		{"empty path", `{build: {path: ""}}`, "stack image build path is invalid"},
		{"blank path", `{build: {path: "  "}}`, "stack image build path is invalid"},
		{"NUL path", `{build: {path: "./bad\0path"}}`, "stack image build path is invalid"},
		{"empty tag", `{tag: "", build: {path: ./absent}}`, "image tag must not be empty"},
		{"no build", `{tag: registry.example/team/node}`, "image mapping requires build"},
		{"unknown field", `{tag: registry.example/team/node, publish: elsewhere, build: {path: ./absent}}`, "field publish"},
		{"numeric argument", `{build: {path: ./absent, args: {PORT: 53}}}`, "must be a string"},
		{"reserved argument", `{build: {path: ./absent, args: {vm_parent_url: nope}}}`, "reserved"},
		{"build digest", `{tag: ` + digest + `, build: {path: ./absent}}`, "stack image build output must use a tag"},
		{"invalid registry reference", `registry.example/UPPERCASE`, "stack image reference is invalid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, "version: \"0.7\"\nname: demo\nvms:\n  node:\n    image: "+test.image+"\n"))
			if err == nil || !strings.Contains(err.Error(), test.problem) {
				t.Fatalf("Load error = %v, want %q", err, test.problem)
			}
		})
	}
}

func TestStackFormatV7RejectsConflictingCanonicalBuilds(t *testing.T) {
	_, err := decode("/work/demo/vm.yaml", []byte(`version: "0.7"
name: demo
vms:
  first:
    image: {tag: registry.example/team/node, build: {path: ./one}}
  second:
    image: {tag: registry.example/team/node:latest, build: {path: ./two}}
`))
	want := `VM "first" and VM "second" declare different builds for image "registry.example/team/node:latest"`
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestStackFormatV7BuildPathDiagnostic(t *testing.T) {
	_, err := decode("/work/demo/vm.yaml", []byte("version: \"0.7\"\nname: demo\nvms:\n  node:\n    image: {build: {path: \"\"}}\n"))
	want := "stack image build path is invalid\n  stack: demo\n  machine: node\n" +
		"  field: image.build.path\n  expected: a nonempty filesystem path without NUL bytes\n" +
		"  hint: set image.build.path to the build directory relative to the stack file or to an absolute path"
	var detail *diagnostic.Error
	if !errors.As(err, &detail) || detail.Code != diagnostic.CodeInvalidInput || err.Error() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestOlderStackFormatsKeepBuildSourceAndImageNameBehavior(t *testing.T) {
	for _, version := range []string{FormatVersion, FormatVersionV2, FormatVersionV3, FormatVersionV4, FormatVersionV5, FormatVersionV6} {
		t.Run(version, func(t *testing.T) {
			path := writeConfig(t, fmt.Sprintf("version: %q\nname: demo\nvms:\n  node:\n    image: registry.example/team/node\n", version))
			config, err := Load(path)
			if err != nil || config.VMs["node"].Image != "registry.example/team/node" {
				t.Fatalf("legacy image = %#v, %v", config.VMs["node"], err)
			}
			data := fmt.Sprintf("version: %q\nname: demo\nvms:\n  node:\n    image: {tag: registry.example/team/node, build: {path: ./absent}}\n", version)
			if version == FormatVersion {
				data = "version: \"0.1\"\nname: demo\nimages:\n  registry.example/team/node: {build: ./absent}\nvms:\n  node: {image: registry.example/team/node}\n"
			}
			if _, err := Load(writeConfig(t, data)); err == nil || !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("legacy format accepted absent source: %v", err)
			}
		})
	}
}

func TestStackFormatV7RetainsEarlierFeatures(t *testing.T) {
	config, err := Load(writeConfig(t, `version: "0.7"
name: lab
devices:
  nic: {image: registry.example/mlx5:latest}
volumes:
  data: {size: 1GiB}
networks:
  provision:
    options: {forward-lldp: true}
    link: {interface: provision0}
vms:
  host:
    image: {tag: registry.example/team/node, build: {path: ./absent}}
    arch: arm64
    machine_type: virt,gic-version=3
    firmware: {image: registry.example/uefi:latest}
    nics: []
    volumes: [{source: data}]
    devices:
      nic: {source: nic, port: host}
`))
	if err != nil {
		t.Fatal(err)
	}
	normalized, err := Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Load(writeConfig(t, string(normalized)))
	if err != nil {
		t.Fatal(err)
	}
	vm := again.VMs["host"]
	if vm.NICs == nil || len(vm.NICs) != 0 || len(vm.Devices) != 1 || len(vm.Volumes) != 1 ||
		vm.FirmwareImage == nil || vm.FirmwareImage.Image != "registry.example/uefi:latest" ||
		vm.Arch != "aarch64" || vm.MachineType != "virt,gic-version=3" ||
		again.Networks["provision"].Link.Interface != "provision0" || !again.Networks["provision"].networkOptions().ForwardLLDP {
		t.Fatalf("format 0.7 lost existing features: %#v", again)
	}
}

func TestStackFormatV7StillRequiresRuntimeAssets(t *testing.T) {
	_, err := Load(writeConfig(t, "version: \"0.7\"\nname: demo\ndevices:\n  nic: {build: ./missing-device-source}\nvms:\n  node:\n    image: {build: {path: ./missing-vm-source}}\n"))
	if err == nil || !strings.Contains(err.Error(), "device build source is not a directory") || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("runtime source validation = %v", err)
	}
}

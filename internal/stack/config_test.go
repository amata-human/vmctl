// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/machinespec"
)

func TestVMConfigFieldsDeclareStackDiffEffect(t *testing.T) {
	typeOfConfig := reflect.TypeFor[VMConfig]()
	for index := 0; index < typeOfConfig.NumField(); index++ {
		field := typeOfConfig.Field(index)
		if !field.IsExported() {
			continue
		}
		effect := stackDiffEffect(field.Tag.Get("stackdiff"))
		switch effect {
		case stackDiffNone, stackDiffReconcile, stackDiffRestart, stackDiffRecreate:
		default:
			t.Errorf("VMConfig.%s stackdiff effect = %q, want a supported effect", field.Name, effect)
		}
	}

	for field, want := range map[string]stackDiffEffect{
		"MachineType":   stackDiffRestart,
		"CPUs":          stackDiffRestart,
		"MemoryMiB":     stackDiffRestart,
		"NICs":          stackDiffReconcile,
		"Firmware":      stackDiffRecreate,
		"FirmwareImage": stackDiffRecreate,
		"Volumes":       stackDiffRestart,
		"Devices":       stackDiffRestart,
		"WaitReady":     stackDiffNone,
	} {
		definition, ok := typeOfConfig.FieldByName(field)
		if !ok {
			t.Fatalf("VMConfig.%s is absent", field)
		}
		if got := stackDiffEffect(definition.Tag.Get("stackdiff")); got != want {
			t.Errorf("VMConfig.%s stackdiff effect = %q, want %q", field, got, want)
		}
	}
}

func TestMachineSpecStackDiffEffectsComeFromVMConfigTags(t *testing.T) {
	typeOfConfig := reflect.TypeFor[VMConfig]()
	for field, stackField := range machineSpecStackFields {
		definition, ok := typeOfConfig.FieldByName(stackField)
		if !ok {
			t.Errorf("machine field %q maps to missing VMConfig.%s", field, stackField)
			continue
		}
		want := stackDiffEffect(definition.Tag.Get("stackdiff"))
		if got := stackDiffEffectForMachineField(field); got != want {
			t.Errorf("stack diff effect for %q = %q, want VMConfig.%s effect %q", field, got, stackField, want)
		}
	}

	for field, want := range map[machinespec.Field]stackDiffEffect{
		machinespec.FieldCPUs:        stackDiffRestart,
		machinespec.FieldMemory:      stackDiffRestart,
		machinespec.FieldNICs:        stackDiffReconcile,
		machinespec.FieldFirmware:    stackDiffRecreate,
		machinespec.FieldMachineType: stackDiffRestart,
		machinespec.FieldIdentity:    stackDiffRecreate,
	} {
		if got := stackDiffEffectForMachineField(field); got != want {
			t.Errorf("stack diff effect for %q = %q, want %q", field, got, want)
		}
	}
}

func TestLoadReportsStructuredStackFileErrors(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "vm.yaml")
		_, err := Load(path)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Load error = %v, want fs.ErrNotExist", err)
		}
		want := "stack file not found\n  expected path: " + path + "\n  hint: use '-f <path>' to select a stack file"
		if err.Error() != want {
			t.Fatalf("Load error = %q, want %q", err, want)
		}
	})

	t.Run("permission", func(t *testing.T) {
		err := stackFileAccessError("/work/vm.yaml", fs.ErrPermission)
		want := "cannot read stack file\n  expected path: /work/vm.yaml\n  reason: permission denied\n  hint: grant read access or select another file"
		if err.Error() != want || !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("stackFileAccessError = %q", err)
		}
	})

	t.Run("directory", func(t *testing.T) {
		path := t.TempDir()
		_, err := Load(path)
		want := "expected a stack file\n  expected path: " + path + "\n  found: directory"
		if err == nil || err.Error() != want {
			t.Fatalf("Load error = %q, want %q", err, want)
		}
	})

	t.Run("invalid", func(t *testing.T) {
		path := writeConfig(t, "vms:\n  node: {image: demo/node, surprise: true}\n")
		_, err := Load(path)
		want := "stack file is invalid\n  source: " + path + "\n  location: line 2\n  problem: field \"surprise\" is not supported\n" +
			"  system error:\n    yaml: unmarshal errors:\n      line 2: field surprise not found in type stack.VMConfig"
		if err == nil || err.Error() != want {
			t.Fatalf("Load error = %q, want %q", err, want)
		}
		if strings.Contains(err.Error(), "hint:") {
			t.Fatalf("empty hint was rendered: %q", err)
		}
	})

	t.Run("removed VM profile", func(t *testing.T) {
		path := writeConfig(t, "vms:\n  node: {profile: default}\n")
		_, err := Load(path)
		want := "stack file is invalid\n  source: " + path + "\n  location: line 2\n  problem: field \"profile\" is not supported\n" +
			"  system error:\n    yaml: unmarshal errors:\n      line 2: field profile not found in type stack.VMConfig"
		if err == nil || err.Error() != want {
			t.Fatalf("Load error = %q, want %q", err, want)
		}
	})
}

func writeConfig(t *testing.T, data string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "vm.yaml")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadStrictConfigAndResolvePaths(t *testing.T) {
	path := writeConfig(t, `version: "0.1"
name: demo
images:
  demo/base: {build: ./build}
networks:
  lab: {mtu: 1400}
vms:
  gateway: {image: demo/base, nics: [{network: lab}]}
  node:
    image: demo/node
    arch: arm64
    cpu_model: max
    machine_type: virt,virtualization=on
    nic_model: virtio-net-pci,romfile=/usr/lib/ipxe/qemu/efi-virtio.rom
    smbios:
      manufacturer: Nvidia
      product: BlueField-3 DPU
      serial: MT020000010003
    firmware: ./OVMF.fd
    nics: [{network: lab}]
    depends_on: [gateway]
    wait_ready: true
    probes:
      readiness: {provider: ssh, user: vm, reboots: 2}
`)
	if err := os.Mkdir(filepath.Join(filepath.Dir(path), "build"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "build", "Image.pkr.hcl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(config.Images["demo/base"].Build) {
		t.Fatalf("paths were not resolved: %#v", config.Images["demo/base"])
	}
	if got, want := config.VMs["node"].Firmware, filepath.Join(filepath.Dir(path), "OVMF.fd"); got != want {
		t.Fatalf("firmware path = %q, want %q", got, want)
	}
	if got, want := config.VMs["node"].Arch, "aarch64"; got != want {
		t.Fatalf("architecture = %q, want %q", got, want)
	}
	if got, want := config.VMs["node"].MachineType, "virt,virtualization=on"; got != want {
		t.Fatalf("machine type = %q, want %q", got, want)
	}
	if got, want := config.VMs["node"].CPUModel, "max"; got != want {
		t.Fatalf("CPU model = %q, want %q", got, want)
	}
	if got, want := config.VMs["node"].NICModel, "virtio-net-pci,romfile=/usr/lib/ipxe/qemu/efi-virtio.rom"; got != want {
		t.Fatalf("NIC model = %q, want %q", got, want)
	}
	smbios := config.VMs["node"].SMBIOS
	if smbios == nil {
		t.Fatal("SMBIOS config is nil")
	}
	if got, want := smbios.Product, "BlueField-3 DPU"; got != want {
		t.Fatalf("SMBIOS product = %q, want %q", got, want)
	}
	if got, want := smbios.Manufacturer, "Nvidia"; got != want {
		t.Fatalf("SMBIOS manufacturer = %q, want %q", got, want)
	}
	if got, want := smbios.Serial, "MT020000010003"; got != want {
		t.Fatalf("SMBIOS serial = %q, want %q", got, want)
	}
	order, err := config.VMOrder()
	if err != nil || strings.Join(order, ",") != "gateway,node" {
		t.Fatalf("order = %v, %v", order, err)
	}
	probe := config.VMs["node"].Probes.Override.Readiness
	if probe.Reboots != 2 || probe.Attempts != 1 {
		t.Fatalf("normalized stack probe = %#v", probe)
	}
	normalized, err := Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(normalized), "version: \"0.1\"\n") {
		t.Fatalf("normalized config did not emit quoted stack version:\n%s", normalized)
	}
	if !strings.Contains(string(normalized), "images:\n") || strings.Contains(string(normalized), "builds:\n") {
		t.Fatalf("normalized config did not emit image-owned builds:\n%s", normalized)
	}
	if strings.Contains(string(normalized), "1000000000") || !strings.Contains(string(normalized), "interval: 1s") {
		t.Fatalf("normalized probe durations are not strings:\n%s", normalized)
	}
	if !strings.Contains(string(normalized), "firmware: "+filepath.Join(filepath.Dir(path), "OVMF.fd")) {
		t.Fatalf("normalized config did not emit resolved firmware path:\n%s", normalized)
	}
	if !strings.Contains(string(normalized), "arch: aarch64") {
		t.Fatalf("normalized config did not emit architecture:\n%s", normalized)
	}
	if !strings.Contains(string(normalized), "machine_type: virt,virtualization=on") {
		t.Fatalf("normalized machine type missing: %s", normalized)
	}
	if !strings.Contains(string(normalized), "cpu_model: max") {
		t.Fatalf("normalized config did not emit CPU model:\n%s", normalized)
	}
	if !strings.Contains(string(normalized), "nic_model: virtio-net-pci,romfile=/usr/lib/ipxe/qemu/efi-virtio.rom") {
		t.Fatalf("normalized config did not emit NIC model:\n%s", normalized)
	}
	wantSMBIOS := "        smbios:\n            manufacturer: Nvidia\n            product: BlueField-3 DPU\n            serial: MT020000010003\n"
	if !strings.Contains(string(normalized), wantSMBIOS) {
		t.Fatalf("normalized config did not emit nested SMBIOS config:\n%s", normalized)
	}
}

func TestLoadStackFormatVersionCompatibility(t *testing.T) {
	t.Run("explicit", func(t *testing.T) {
		config, err := Load(writeConfig(t, "version: \"0.1\"\nnetworks:\n  lab: {}\n"))
		if err != nil || config.Version != FormatVersion {
			t.Fatalf("Load() version = %q, error = %v", config.Version, err)
		}
	})

	t.Run("legacy unversioned", func(t *testing.T) {
		config, err := Load(writeConfig(t, "networks:\n  lab: {}\n"))
		if err != nil || config.Version != FormatVersion {
			t.Fatalf("Load() legacy version = %q, error = %v", config.Version, err)
		}
		normalized, marshalErr := Marshal(config)
		if marshalErr != nil || !strings.HasPrefix(string(normalized), "version: \"0.1\"\n") {
			t.Fatalf("Marshal() legacy config = %q, error = %v", normalized, marshalErr)
		}
	})

	for name, declaration := range map[string]string{
		"numeric":     "version: 0.1",
		"null":        "version:",
		"blank":       "version: \"\"",
		"malformed":   "version: \"0.1.0\"",
		"unsupported": "version: \"2\"",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, declaration+"\nnetworks:\n  lab: {}\n")
			_, err := Load(path)
			if err == nil {
				t.Fatal("Load() succeeded, want version error")
			}
			if !strings.Contains(err.Error(), "source: "+path) || !strings.Contains(err.Error(), "location: line 1") {
				t.Fatalf("Load() error lacks source location: %v", err)
			}
			if name == "numeric" || name == "null" {
				if !strings.Contains(err.Error(), `problem: field "version" must be a string`) {
					t.Fatalf("Load() error = %v", err)
				}
			} else if !strings.Contains(err.Error(), "stack format version") || !strings.Contains(err.Error(), `supported versions are "0.1", "0.2", "0.3", "0.4", "0.5", "0.6", "0.7", and "1.0"`) {
				t.Fatalf("Load() error = %v", err)
			}
		})
	}
}

func TestLoadAcceleratorIsSupportedWithoutAFormatVersionBump(t *testing.T) {
	versions := map[string]string{
		"unversioned": "",
		"0.1":         "version: \"0.1\"\n",
		"0.2":         "version: \"0.2\"\n",
		"0.3":         "version: \"0.3\"\n",
		"0.4":         "version: \"0.4\"\n",
	}
	for name, prefix := range versions {
		t.Run(name, func(t *testing.T) {
			config, err := Load(writeConfig(t, prefix+"vms:\n  node: {image: demo/node, accelerator: TCG}\n"))
			if err != nil {
				t.Fatal(err)
			}
			if got := config.VMs["node"].Accelerator; got != "tcg" {
				t.Fatalf("accelerator = %q, want tcg", got)
			}
			normalized, err := Marshal(config)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(normalized), "accelerator: tcg") {
				t.Fatalf("normalized config omitted accelerator:\n%s", normalized)
			}
		})
	}
}

func TestLoadAcceleratorDefaultsToAutoAndRejectsInvalidValues(t *testing.T) {
	config, err := Load(writeConfig(t, "vms:\n  node: {image: demo/node}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := config.VMs["node"].Accelerator; got != "" {
		t.Fatalf("omitted accelerator = %q, want an omitted value interpreted as auto", got)
	}

	for name, value := range map[string]string{"unsupported": "hvf", "non-string": "42"} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeConfig(t, "vms:\n  node: {image: demo/node, accelerator: "+value+"}\n"))
			if err == nil {
				t.Fatal("Load() accepted an invalid accelerator")
			}
		})
	}
}

func TestMarshalRejectsUnsupportedStackFormatVersion(t *testing.T) {
	_, err := Marshal(Config{Version: "2"})
	if err == nil || err.Error() != `stack format version "2" is unsupported; supported versions are "0.1", "0.2", "0.3", "0.4", "0.5", "0.6", "0.7", and "1.0"` {
		t.Fatalf("Marshal() error = %v", err)
	}
}

func TestLoadStackFormatV3NormalizesManagedNetworkLinks(t *testing.T) {
	path := writeConfig(t, `version: "0.3"
name: demo
networks:
  admin:
    mtu: 1500
    link:
      interface: admin0
  private: {}
`)
	config, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if config.Version != FormatVersionV3 {
		t.Fatalf("version = %q, want %q", config.Version, FormatVersionV3)
	}
	if got := config.Networks["admin"].Link; got == nil || got.Interface != "admin0" {
		t.Fatalf("admin link = %#v", got)
	}
	if config.Networks["private"].Link != nil || config.Networks["private"].MTU != 1500 {
		t.Fatalf("private network = %#v", config.Networks["private"])
	}
	normalized, err := Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	want := `version: "0.3"
name: demo
networks:
    admin:
        mtu: 1500
        link:
            interface: admin0
    private:
        mtu: 1500
`
	if string(normalized) != want {
		t.Fatalf("normalized config =\n%s\nwant:\n%s", normalized, want)
	}
}

func TestLoadStackFormatV3RejectsInvalidManagedNetworkLinks(t *testing.T) {
	for name, data := range map[string]string{
		"format 0.2":        "version: \"0.2\"\nnetworks:\n  admin: {link: {interface: admin0}}\n",
		"missing interface": "version: \"0.3\"\nnetworks:\n  admin: {link: {}}\n",
		"null link":         "version: \"0.3\"\nnetworks:\n  admin: {link: null}\n",
		"scalar link":       "version: \"0.3\"\nnetworks:\n  admin: {link: admin0}\n",
		"blank interface":   "version: \"0.3\"\nnetworks:\n  admin: {link: {interface: \" \"}}\n",
		"numeric interface": "version: \"0.3\"\nnetworks:\n  admin: {link: {interface: 7}}\n",
		"long interface":    "version: \"0.3\"\nnetworks:\n  admin: {link: {interface: interface-name-16}}\n",
		"unknown field":     "version: \"0.3\"\nnetworks:\n  admin: {link: {interface: admin0, kind: veth}}\n",
		"external":          "version: \"0.3\"\nnetworks:\n  admin: {name: shared, external: true, link: {interface: admin0}}\n",
		"duplicate target":  "version: \"0.3\"\nnetworks:\n  admin: {link: {interface: uplink0}}\n  fabric: {link: {interface: uplink0}}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, data)); err == nil {
				t.Fatal("Load() succeeded, want managed-link validation error")
			}
		})
	}
}

func TestLoadStackFormatV4NormalizesNamedBlockVolumes(t *testing.T) {
	path := writeConfig(t, `version: "0.4"
name: demo
volumes:
  data:
    size: 40GiB
vms:
  node:
    image: demo/node
    volumes:
      - source: data
        read_only: true
`)
	config, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if config.Version != FormatVersionV4 || config.Volumes["data"].SizeBytes != 40<<30 {
		t.Fatalf("normalized volumes = %#v", config.Volumes)
	}
	attachments := config.VMs["node"].Volumes
	if len(attachments) != 1 || attachments[0].Source != "data" || !attachments[0].ReadOnly {
		t.Fatalf("normalized attachments = %#v", attachments)
	}
	normalized, err := Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`version: "0.4"`, "volumes:\n    data:\n        size: 40GiB", "        volumes:\n            - source: data\n              read_only: true"} {
		if !strings.Contains(string(normalized), want) {
			t.Fatalf("normalized config missing %q:\n%s", want, normalized)
		}
	}
}

func TestLoadStackFormatV4RejectsInvalidNamedBlockVolumes(t *testing.T) {
	for name, data := range map[string]string{
		"old format":         "version: \"0.3\"\nvolumes:\n  data: {size: 1GiB}\n",
		"missing size":       "version: \"0.4\"\nvolumes:\n  data: {}\n",
		"numeric size":       "version: \"0.4\"\nvolumes:\n  data: {size: 1}\n",
		"ambiguous unit":     "version: \"0.4\"\nvolumes:\n  data: {size: 1GB}\n",
		"unknown source":     "version: \"0.4\"\nvms:\n  node: {image: base, volumes: [{source: missing}]}\n",
		"repeated source":    "version: \"0.4\"\nvolumes:\n  data: {size: 1GiB}\nvms:\n  one: {image: base, volumes: [{source: data}]}\n  two: {image: base, volumes: [{source: data}]}\n",
		"invalid local name": "version: \"0.4\"\nvolumes:\n  nested/data: {size: 1GiB}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, data)); err == nil {
				t.Fatal("Load() succeeded, want volume validation error")
			}
		})
	}
}

func TestLoadStackFormatV2NormalizesInlineImageBuilds(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"node", "shared"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "Image.pkr.hcl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "vm.yaml")
	data := `version: "0.2"
name: demo
vms:
  node:
    image:
      build:
        path: ./node
        args:
          CIDR: 10.77.0.0/24
          EMPTY: ""
  first:
    image:
      tag: library/shared
      build: {path: ./shared, args: {ROLE: worker}}
  second:
    image:
      tag: library/shared
      build: {path: ./shared, args: {ROLE: worker}}
  external:
    image: registry.example/base
`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := config.VMs["node"].Image, "demo/node"; got != want {
		t.Fatalf("inferred image tag = %q, want %q", got, want)
	}
	if got, want := config.VMs["node"].ImageBuild.Path, filepath.Join(dir, "node"); got != want {
		t.Fatalf("normalized image build path = %q, want %q", got, want)
	}
	if got := config.VMs["node"].ImageBuild.Args["CIDR"]; got != "10.77.0.0/24" {
		t.Fatalf("image build argument = %q", got)
	}
	builds := config.ImageBuilds()
	if len(builds) != 2 || builds["demo/node"].Path != filepath.Join(dir, "node") || builds["library/shared"].Arguments["ROLE"] != "worker" {
		t.Fatalf("image builds = %#v", builds)
	}
	normalized, err := Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	wantFragments := []string{
		`version: "0.2"`,
		"image:\n            tag: demo/node\n            build:\n                path: " + filepath.Join(dir, "node"),
		"CIDR: 10.77.0.0/24",
		"image: registry.example/base",
	}
	for _, want := range wantFragments {
		if !strings.Contains(string(normalized), want) {
			t.Fatalf("normalized config lacks %q:\n%s", want, normalized)
		}
	}
}

func TestLoadStackFormatV2InfersTagFromDefaultStackName(t *testing.T) {
	dir := t.TempDir()
	buildDir := filepath.Join(dir, "node")
	if err := os.Mkdir(buildDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(buildDir, "Image.pkr.hcl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "vm.yaml")
	if err := os.WriteFile(path, []byte("version: \"0.2\"\nvms:\n  node:\n    image:\n      build: {path: ./node}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := config.VMs["node"].Image, filepath.Base(dir)+"/node"; got != want {
		t.Fatalf("inferred image tag = %q, want %q", got, want)
	}
}

func TestLoadRejectsInvalidStackFormatV2ImageBuilds(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"one", "two"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "Image.pkr.hcl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cases := map[string]string{
		"top-level images": "version: \"0.2\"\nimages:\n  demo/base: {build: ./one}\n",
		"mapping in 0.1":   "version: \"0.1\"\nvms:\n  node:\n    image: {build: {path: ./one}}\n",
		"missing build":    "version: \"0.2\"\nvms:\n  node:\n    image: {tag: demo/node}\n",
		"empty tag":        "version: \"0.2\"\nvms:\n  node:\n    image: {tag: \"\", build: {path: ./one}}\n",
		"missing path":     "version: \"0.2\"\nvms:\n  node:\n    image: {build: {path: \"\"}}\n",
		"numeric arg":      "version: \"0.2\"\nvms:\n  node:\n    image: {build: {path: ./one, args: {PORT: 53}}}\n",
		"reserved arg":     "version: \"0.2\"\nvms:\n  node:\n    image: {build: {path: ./one, args: {vm_parent_url: nope}}}\n",
		"unknown field":    "version: \"0.2\"\nvms:\n  node:\n    image: {build: {path: ./one, surprise: true}}\n",
		"conflicting tag": "version: \"0.2\"\nvms:\n  first:\n    image: {tag: demo/shared, build: {path: ./one}}\n" +
			"  second:\n    image: {tag: demo/shared, build: {path: ./two}}\n",
		"conflicting empty arguments": "version: \"0.2\"\nvms:\n  first:\n    image: {tag: demo/shared, build: {path: ./one, args: {A: \"\"}}}\n" +
			"  second:\n    image: {tag: demo/shared, build: {path: ./one, args: {B: \"\"}}}\n",
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".yaml")
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("Load() succeeded, want validation error")
			}
		})
	}
}

func TestLoadRejectsUnknownFieldsAliasesAndCycles(t *testing.T) {
	for name, data := range map[string]string{
		"unknown":           "vms:\n  node: {image: x, surprise: true}\n",
		"alias":             "vms:\n  node: &node {image: x}\n",
		"duplicate":         "vms:\n  one: {image: x}\nvms:\n  two: {image: x}\n",
		"scalar":            "vms:\n  node: {image: 42}\n",
		"duration":          "vms:\n  node: {image: x, wait_ready: true, ready_timeout: soon}\n",
		"architecture":      "vms:\n  node: {image: x, arch: mips}\n",
		"architecture type": "vms:\n  node: {image: x, arch: 64}\n",
		"accelerator":       "vms:\n  node: {image: x, accelerator: hvf}\n",
		"accelerator type":  "vms:\n  node: {image: x, accelerator: 64}\n",
		"Machine type":      "vms:\n  node: {image: x, machine_type: 64}\n",
		"CPU model type":    "vms:\n  node: {image: x, cpu_model: 64}\n",
		"unknown SMBIOS":    "vms:\n  node: {image: x, smbios: {vendor: Nvidia}}\n",
		"SMBIOS value type": "vms:\n  node: {image: x, smbios: {manufacturer: 42}}\n",
		"cycle":             "vms:\n  one: {image: x, depends_on: [two]}\n  two: {image: x, depends_on: [one]}\n",
		"old builds block":  "builds:\n  base: {directory: ./build, tag: demo/base}\n",
		"old VM build":      "vms:\n  node: {build: base}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, data)); err == nil {
				t.Fatal("Load succeeded, want error")
			}
		})
	}
}

func TestLoadRejectsLegacyTopLevelSMBIOSFields(t *testing.T) {
	for _, field := range []string{"smbios_manufacturer", "smbios_product", "smbios_serial"} {
		t.Run(field, func(t *testing.T) {
			path := writeConfig(t, "vms:\n  node: {image: demo/node, "+field+": legacy}\n")
			_, err := Load(path)
			want := "stack file is invalid\n  source: " + path + "\n  location: line 2\n  problem: field \"" + field + "\" is not supported\n" +
				"  system error:\n    yaml: unmarshal errors:\n      line 2: field " + field + " not found in type stack.VMConfig"
			if err == nil || err.Error() != want {
				t.Fatalf("Load error = %q, want %q", err, want)
			}
		})
	}
}

func TestLoadRejectsEmptySMBIOSMapping(t *testing.T) {
	for name, value := range map[string]string{"empty": "{}", "null": "null"} {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, "vms:\n  node: {image: demo/node, smbios: "+value+"}\n")
			_, err := Load(path)
			problem := "VM \"node\" smbios must set at least one of manufacturer, product, or serial"
			want := "stack file is invalid\n  source: " + path + "\n  location: line 2\n  problem: " + problem + "\n  system error: line 2: " + problem
			if err == nil || err.Error() != want {
				t.Fatalf("Load error = %q, want %q", err, want)
			}
		})
	}
}

func TestPowerTargetIsAnImplicitMachineDependency(t *testing.T) {
	config := Config{Name: "demo", VMs: map[string]VMConfig{
		"a-bmc":  {Image: "base", PowerTarget: "z-host"},
		"z-host": {Image: "base"},
	}}
	if err := config.Validate(); err != nil {
		t.Fatal(err)
	}
	order, err := config.VMOrder()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(order, ","); got != "z-host,a-bmc" {
		t.Fatalf("order = %q", got)
	}
}

func TestStackRejectsMultipleBMCsForOnePowerTarget(t *testing.T) {
	config := Config{Name: "demo", VMs: map[string]VMConfig{
		"host":  {Image: "base"},
		"bmc-a": {Image: "base", PowerTarget: "host"},
		"bmc-b": {Image: "base", PowerTarget: "host"},
	}}
	if err := config.Validate(); err == nil || !strings.Contains(err.Error(), "both control power_target") {
		t.Fatalf("validation error = %v", err)
	}
}

func TestLoadGuestEnvironment(t *testing.T) {
	config, err := Load(writeConfig(t, `vms:
  dhcp:
    image: demo/dhcp
    env:
      DHCP_CIDR: {value: 10.0.0.0/8}
      EMPTY: {value: ""}
      TOKEN:
        valueFrom:
          env: LAB_TOKEN
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := config.VMs["dhcp"].Env["DHCP_CIDR"].Value; got == nil || *got != "10.0.0.0/8" {
		t.Fatalf("DHCP_CIDR = %#v", got)
	}
	resolved, err := config.VMs["dhcp"].ResolveEnv(func(name string) (string, bool) {
		return map[string]string{"LAB_TOKEN": "runtime-secret"}[name], name == "LAB_TOKEN"
	})
	if err != nil || resolved["TOKEN"] != "runtime-secret" || resolved["EMPTY"] != "" {
		t.Fatalf("resolved environment = %#v, %v", resolved, err)
	}
	normalized, err := Marshal(config)
	if err != nil || !strings.Contains(string(normalized), "value: 10.0.0.0/8") ||
		!strings.Contains(string(normalized), "env: LAB_TOKEN") || strings.Contains(string(normalized), "runtime-secret") {
		t.Fatalf("normalized environment = %q, %v", normalized, err)
	}
}

func TestLoadRejectsInvalidGuestEnvironment(t *testing.T) {
	for name, environment := range map[string]string{
		"invalid name":    "1CIDR: value",
		"numeric value":   "PORT: 53",
		"boolean value":   "ENABLED: true",
		"carriage return": `VALUE: "one\rtwo"`,
		"both sources":    "VALUE: {value: literal, valueFrom: {env: SOURCE}}",
		"neither source":  "VALUE: {}",
		"empty source":    "VALUE: {valueFrom: {env: \"\"}}",
		"numeric source":  "VALUE: {valueFrom: {env: 42}}",
	} {
		t.Run(name, func(t *testing.T) {
			data := "vms:\n  node:\n    image: demo/node\n    env:\n      " + environment + "\n"
			if _, err := Load(writeConfig(t, data)); err == nil {
				t.Fatal("Load succeeded, want environment validation error")
			}
		})
	}
}

func TestLoadNormalizesOrderedNICs(t *testing.T) {
	config, err := Load(writeConfig(t, `networks:
  admin: {}
  data: {}
vms:
  multi:
    image: demo/node
    nics:
      - {network: admin, ip: "10.0.0.2/24", mac: "02-00-00-00-00-11"}
      - {network: data}
`))
	if err != nil {
		t.Fatal(err)
	}
	multi := config.VMs["multi"]
	if len(multi.NICs) != 2 || multi.NICs[0].Network != "admin" || multi.NICs[0].MAC != "02:00:00:00:00:11" {
		t.Fatalf("normalized multi NICs = %#v", multi.NICs)
	}
	data, err := Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "nics:") {
		t.Fatalf("normalized config did not emit nics only:\n%s", data)
	}
}

func TestLoadAllowsNICToReferenceNetworkOutsideStack(t *testing.T) {
	config, err := Load(writeConfig(t, `name: consumer
vms:
  node:
    image: demo/node
    nics:
      - network: lab
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := config.VMs["node"].NICs[0].Network; got != "lab" {
		t.Fatalf("NIC network = %q, want lab", got)
	}
	if len(config.Networks) != 0 {
		t.Fatalf("implicit network was added to stack configuration: %#v", config.Networks)
	}
}

func TestLoadRejectsInvalidNICForms(t *testing.T) {
	for name, vm := range map[string]string{
		"mixed":     "network: lab\n    nics: [{network: lab}]",
		"duplicate": "nics: [{network: lab}, {network: lab}]",
		"multicast": `nics: [{network: lab, mac: "01:00:00:00:00:01"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, "networks:\n  lab: {}\nvms:\n  node:\n    image: demo/node\n    "+vm+"\n")
			if _, err := Load(path); err == nil {
				t.Fatal("Load succeeded, want NIC validation error")
			}
		})
	}
}

func TestLoadRejectsRemovedCrossNodeNetworkField(t *testing.T) {
	_, err := Load(writeConfig(t, `networks:
  provisioning:
    mtu: 1300
    cross_node:
      segment: 9a8f5d98-7f87-4a75-9f67-dbe3113e2687
      vni: 7700
`))
	if err == nil || !strings.Contains(err.Error(), `field "cross_node" is not supported`) {
		t.Fatalf("Load error = %v, want removed cross_node field rejection", err)
	}
}

func TestHugeTLBStackConfiguration(t *testing.T) {
	for _, field := range []string{"", "    hugetlb_backed: false\n", "    hugetlb_backed: true\n"} {
		config, err := decode("/tmp/vm.yaml", []byte("vms:\n  node:\n    image: base\n"+field))
		if err != nil {
			t.Fatal(err)
		}
		want := strings.Contains(field, "true")
		if config.VMs["node"].HugetlbBacked != want {
			t.Fatalf("field=%q: %+v", field, config.VMs["node"])
		}
		encoded, err := Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		roundtrip, err := decode("/tmp/vm.yaml", encoded)
		if err != nil {
			t.Fatal(err)
		}
		if roundtrip.VMs["node"].HugetlbBacked != want {
			t.Fatal("round trip changed HugeTLB setting")
		}
	}
	for _, value := range []string{"1", "null", "yes", "\"true\"", "[]"} {
		_, err := decode("/tmp/vm.yaml", []byte("vms:\n  node:\n    image: base\n    hugetlb_backed: "+value+"\n"))
		if err == nil || err.Error() != "line 4: hugetlb_backed must be a boolean" {
			t.Fatalf("value=%s error=%v", value, err)
		}
	}
	if got := stackDiffEffectForMachineField(machinespec.FieldHugetlbBacked); got != stackDiffRestart {
		t.Fatalf("effect=%s", got)
	}
}

func TestMemoryMergeStackConfiguration(t *testing.T) {
	for _, test := range []struct {
		field string
		want  *bool
	}{
		{"", nil},
		{"    memory_merge: true\n", new(true)},
		{"    memory_merge: false\n", new(false)},
	} {
		config, err := decode("/tmp/vm.yaml", []byte("vms:\n  node:\n    image: base\n"+test.field))
		if err != nil {
			t.Fatal(err)
		}
		if got := config.VMs["node"].MemoryMerge; !reflect.DeepEqual(got, test.want) {
			t.Fatalf("field=%q: %+v", test.field, config.VMs["node"])
		}
		encoded, err := Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), "memory_merge") != (test.want != nil) {
			t.Fatalf("field=%q normalized output:\n%s", test.field, encoded)
		}
		roundtrip, err := decode("/tmp/vm.yaml", encoded)
		if err != nil {
			t.Fatal(err)
		}
		if got := roundtrip.VMs["node"].MemoryMerge; !reflect.DeepEqual(got, test.want) {
			t.Fatal("round trip changed memory merge setting")
		}
	}
	for _, value := range []string{"1", "null", "yes", "\"false\"", "[]"} {
		_, err := decode("/tmp/vm.yaml", []byte("vms:\n  node:\n    image: base\n    memory_merge: "+value+"\n"))
		if err == nil || err.Error() != "line 4: memory_merge must be a boolean" {
			t.Fatalf("value=%s error=%v", value, err)
		}
	}
	for _, value := range []string{"true", "false"} {
		for _, property := range []string{"mem-merge=off", "mem-merge=on"} {
			_, err := decode("/tmp/vm.yaml", []byte("vms:\n  node:\n    image: base\n    machine_type: virt,virtualization=on,"+property+"\n    memory_merge: "+value+"\n"))
			want := `VM "node" memory_merge conflicts with "` + property + `" in machine_type; set only one`
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("memory_merge=%s %s error=%v, want %q", value, property, err, want)
			}
		}
	}
	// The property-first form of machine_type conflicts as well.
	if _, err := decode("/tmp/vm.yaml", []byte("vms:\n  node:\n    image: base\n    machine_type: mem-merge=off,type=virt\n    memory_merge: true\n")); err == nil || !strings.Contains(err.Error(), `memory_merge conflicts with "mem-merge=off" in machine_type; set only one`) {
		t.Fatalf("property-first mem-merge error=%v", err)
	}
	if _, err := decode("/tmp/vm.yaml", []byte("vms:\n  node:\n    image: base\n    machine_type: virt,mem-merge=off\n")); err != nil {
		t.Fatalf("mem-merge in machine_type without memory_merge: %v", err)
	}
	if got := stackDiffEffectForMachineField(machinespec.FieldMemoryMerge); got != stackDiffRestart {
		t.Fatalf("effect=%s", got)
	}
}

func TestTPMStackConfiguration(t *testing.T) {
	for _, field := range []string{"", "    tpm: {}\n", "    tpm:\n      {}\n"} {
		config, err := decode("/tmp/vm.yaml", []byte("vms:\n  node:\n    image: base\n"+field))
		if err != nil {
			t.Fatal(err)
		}
		want := field != ""
		if got := config.VMs["node"].TPM != nil; got != want {
			t.Fatalf("field=%q: %+v", field, config.VMs["node"])
		}
		encoded, err := Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(encoded), "tpm: {}\n"); got != want {
			t.Fatalf("field=%q: normalized output:\n%s", field, encoded)
		}
		roundtrip, err := decode("/tmp/vm.yaml", encoded)
		if err != nil {
			t.Fatal(err)
		}
		if got := roundtrip.VMs["node"].TPM != nil; got != want {
			t.Fatal("round trip changed TPM setting")
		}
	}
	for _, value := range []string{"true", "false", "1", "null", "\"{}\"", "[]"} {
		_, err := decode("/tmp/vm.yaml", []byte("vms:\n  node:\n    image: base\n    tpm: "+value+"\n"))
		if err == nil || err.Error() != "line 4: tpm must be a mapping; use tpm: {} to attach a TPM and omit tpm for none" {
			t.Fatalf("value=%s error=%v", value, err)
		}
	}
	_, err := decode("/tmp/vm.yaml", []byte("vms:\n  node:\n    image: base\n    tpm:\n      version: \"2.0\"\n"))
	if err == nil || err.Error() != "yaml: unmarshal errors:\n  line 5: field version not found in type stack.TPMConfig" {
		t.Fatalf("unknown TPM key error = %v", err)
	}
	if got := stackDiffEffectForMachineField(machinespec.FieldTPM); got != stackDiffRestart {
		t.Fatalf("effect=%s", got)
	}
}

func TestMultilineGuestEnvironment(t *testing.T) {
	const value = "first\nsecond\n"
	config, err := Load(writeConfig(t, `vms:
  node:
    image: demo/node
    env:
      LITERAL:
        value: |
          first
          second
      REFERENCED:
        valueFrom:
          env: MULTILINE_INPUT
`))
	if err != nil {
		t.Fatal(err)
	}
	check := func(config Config) {
		t.Helper()
		resolved, err := config.VMs["node"].ResolveEnv(func(name string) (string, bool) {
			return value, name == "MULTILINE_INPUT"
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"LITERAL", "REFERENCED"} {
			if resolved[name] != value {
				t.Fatalf("%s = %q, want %q", name, resolved[name], value)
			}
		}
	}
	check(config)
	normalized, err := Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(writeConfig(t, string(normalized)))
	if err != nil {
		t.Fatal(err)
	}
	check(reloaded)
}

func TestNetbootStackConfiguration(t *testing.T) {
	for _, test := range []struct {
		field string
		want  []string
	}{
		{"", nil},
		{"    netboot:\n      protocols: [http]\n", []string{"http"}},
		{"    netboot:\n      protocols: [pxe, http]\n", nil},
		{"    netboot:\n      protocols: [http, pxe]\n", nil},
	} {
		config, err := decode("/tmp/vm.yaml", []byte("vms:\n  dpu:\n    image: base\n    firmware: /firmware/edk2.fd\n"+test.field))
		if err != nil {
			t.Fatal(err)
		}
		if got := config.VMs["dpu"].NetbootProtocols(); !reflect.DeepEqual(got, test.want) {
			t.Fatalf("field=%q: protocols=%v want=%v", test.field, got, test.want)
		}
		encoded, err := Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		roundtrip, err := decode("/tmp/vm.yaml", encoded)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(roundtrip.VMs["dpu"].Netboot, config.VMs["dpu"].Netboot) {
			t.Fatalf("round trip changed netboot: %+v", roundtrip.VMs["dpu"].Netboot)
		}
	}
	firmware := "    firmware: /firmware/edk2.fd\n"
	for _, test := range []struct{ yaml, want string }{
		{firmware + "    netboot:\n      protocols: [pxe]\n", `VM "dpu" netboot.protocols cannot disable "http": EDK2 firmware has no runtime setting that turns off UEFI HTTP boot`},
		{firmware + "    netboot:\n      protocols: [tftp]\n", `VM "dpu" netboot.protocols "tftp" is unsupported; use "pxe" or "http"`},
		{firmware + "    netboot:\n      protocols: [http, http]\n", `VM "dpu" netboot.protocols lists "http" more than once`},
		{firmware + "    netboot:\n      protocols: []\n", `VM "dpu" netboot.protocols must list "http", or "pxe" and "http"`},
		{firmware + "    netboot: {}\n", `VM "dpu" netboot.protocols must list "http", or "pxe" and "http"`},
		{firmware + "    netboot:\n      protocols: [true]\n", `line 6: netboot protocols must be strings`},
		{firmware + "    netboot:\n      order: [http]\n", `field order not found`},
		{"    netboot:\n      protocols: [http]\n", `VM "dpu" netboot.protocols [http] requires firmware`},
	} {
		_, err := decode("/tmp/vm.yaml", []byte("vms:\n  dpu:\n    image: base\n"+test.yaml))
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("yaml=%q error=%v want %q", test.yaml, err, test.want)
		}
	}
	// The firmware default needs no firmware: it changes nothing.
	if _, err := decode("/tmp/vm.yaml", []byte("vms:\n  dpu:\n    image: base\n    netboot:\n      protocols: [pxe, http]\n")); err != nil {
		t.Fatal(err)
	}
	if got := stackDiffEffectForMachineField(machinespec.FieldNetbootProtocols); got != stackDiffRecreate {
		t.Fatalf("effect=%s", got)
	}
	if got := machineDriftLabel(machinespec.FieldNetbootProtocols); got != "netboot protocols" {
		t.Fatalf("label=%q", got)
	}
}

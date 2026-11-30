<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Boot firmware packages

Stack formats `0.5` and `0.6` can select boot firmware from an OCI registry:

```yaml
version: "0.5"
name: lab
vms:
  host:
    image: my-vm-image
    firmware:
      image: registry.example.com/team/uefi:1.0.0
```

`firmware.image` accepts a tag or `repository@sha256:...` reference. `vm stack
build` and `vm stack up` fetch missing packages and verify their manifests,
metadata, and payload digests. The guest architecture selects the package,
including when the host uses another architecture. Package metadata must also
support the guest's QEMU machine type (`q35` by default for x86_64, `virt` for
aarch64).

Each created VM records the reference and resolved manifest digest. Moving a
registry tag or explicitly pulling newer content does not update an existing
VM's firmware. Missing cache entries are recovered using the saved digest;
corrupt entries cause an error. Changing the stack firmware reference requires
VM recreation, as changing a firmware file path does. Save any needed guest
data before recreating a VM.

Existing `firmware: ./OVMF.fd` paths and omitted firmware settings retain their
behavior in every supported stack format. Relative paths resolve against the
stack file. Firmware mappings require format `0.5` or `0.6`; existing files need no
migration.

## Package commands

```sh
vm firmware package push ./uefi-package registry.example.com/team/uefi:1.0.0
vm firmware package pull --arch x86_64 registry.example.com/team/uefi:1.0.0
vm firmware package list
vm firmware package list registry.example.com/team/uefi --format json
```

The existing `vm firmware pull`, `vm firmware push`, and `vm firmware list` commands
remain available. Both list spellings default to a table and accept `--format json`
or `--json` for complete metadata.

Pull defaults to the host architecture; use `--arch aarch64` for an ARM guest.
Push accepts a package directory, a release directory containing one package
per architecture, or a locally cached manifest digest. Existing tags cannot be
changed unless `--replace` is supplied. Registry authentication uses the same
credentials as `vm image login`.

## Package format

A package directory contains `package.json` and one regular `firmware.bin`
file. The payload is a complete boot firmware image suitable for QEMU's `-bios`
option, such as a combined OVMF image. Separate code/variables pflash images and
persistent NVRAM are not part of this format.

```json
{
  "schema": "vm.firmware/registry/v1",
  "name": "uefi",
  "version": "1.0.0",
  "platform": {"os": "unknown", "architecture": "amd64", "variant": ""},
  "guest_machines": ["q35"],
  "firmware": {
    "digest": "sha256:<64 lowercase hexadecimal digits>",
    "size": 4194304
  }
}
```

Set `firmware.digest` and `firmware.size` to the actual SHA-256 digest and byte
length of `firmware.bin`. The payload must be nonempty and at most 64 MiB.
Architecture is `amd64` or `arm64`; OS is `unknown` because this is guest boot
firmware rather than host executable code. No CPU variant is declared. Release
variants must have the same package name and semantic version. Firmware
integrity and declared guest compatibility are checked; publishers remain
responsible for producing working firmware.

The OCI artifact type is `application/vnd.vmctl.firmware.v1`. Metadata uses
`application/vnd.vmctl.firmware.config.v1+json`; the single gzip-compressed tar
layer uses `application/vnd.vmctl.firmware.layer.v1.tar+gzip` and contains only
`firmware.bin`. Multi-architecture releases use an OCI index. Device packages
and ordinary container images cannot be used as firmware packages.

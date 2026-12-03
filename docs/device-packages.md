<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Native device packages

`vm device package` builds native device libraries into a local package cache and
distributes them through OCI registries, including NVCR. Pulling, listing, and
republishing packages do not invoke Go, a C compiler, Docker, or device source
code. Only `vm device package build` compiles source. The existing `vm devices`
commands remain available.

```sh
# Compile a device into the local cache; no registry is involved.
vm device package build ./devices/simple --tag localhost/simple:dev

# Uses the same registry credentials as image transfers.
vm image login nvcr.io --username '$oauthtoken' --password-stdin

# Select the package matching the host's OS and CPU architecture.
vm device package pull nvcr.io/<org>/<team>/device-simple:1.0.0

# Show locally available packages, including version and compatibility metadata.
vm device package list
vm device package list --format json

# Show published versions and host platforms in a specific repository.
vm device package list nvcr.io/<org>/<team>/device-simple

# Publish a prepared directory or republish a locally cached manifest digest.
vm device package push ./release/simple nvcr.io/<org>/<team>/device-simple:1.0.0
vm device package push sha256:<local-manifest-digest> nvcr.io/<org>/<team>/device-simple:copy
```

## Build a package

`vm device package build <directory>` compiles a device's Go main package with the
host Go toolchain and C compiler and installs the result in the local package
cache. It prints the package's manifest digest. Install both tools with
`sudo vm host setup --apply --device-builds`; see
[host setup](host-setup.md#native-device-build-tools).

A device is its own Go module: the directory, or one of its parents, contains
the device's `go.mod`. The device imports only the device SDK,
`github.com/NVIDIA/vmctl/pkg/device` and `pkg/device/native`, and never
another device. `vm` embeds that SDK and compiles every device against it, so
no Vmctl checkout or module download is needed and the SDK always matches the
installed `vm`. The build works on a private copy of the module whose `go.mod`
requires the embedded SDK; the device's own `go.mod` and `go.sum` are never
changed. Its `go.mod` may also keep a `replace` of Vmctl to a local checkout
for editing and testing outside `vm`. A device that imports any other Vmctl
package fails to compile.

| Option | Default | Meaning |
| --- | --- | --- |
| `--tag`, `-t` | none | Also record the package under this local `registry/repository:tag` reference. The registry host is not contacted. |
| `--version` | `0.0.0-dev` | Release version recorded in the package metadata. |

The build runs the package's `main`, which must call
`native.WriteDescriptor(os.Stdout)`, to record the interface declared by the
device's setup callbacks. No `device.json` is read or written in the source
tree. The rest of the metadata is filled in for the host:

| Field | Value |
| --- | --- |
| `platform` | The host OS and architecture, with the portable `v1` (amd64) or `v8` (arm64) baseline. |
| `runtime.qemu_versions` | The QEMU release used by the managed native runtime. |
| `libc.minimum_version` | The newest `GLIBC_` symbol version the compiled library imports. |
| `guest_architectures`, `guest_machines` | Both `x86_64`/`q35` and `aarch64`/`virt`. |

Builds are cached like image builds, which are keyed by their build
directory. A device's key is the hash of its whole module directory, excluding
`.git`, with the embedded SDK's hash as an additional input. It also covers the
main package's path within the module, the Go version and target settings
(`GOARCH`, CPU level, `CC`, cgo flags, and `GOFLAGS`), the compiler flags, and
`--version`. When a previous build with the same key is still cached, its
package is reused without compiling, so any file change in the module, or a
different `vm` SDK, builds again. The C compiler's own version is not part of
the key. Dependencies outside the module are identified by the versions and
checksums in its `go.mod` and `go.sum`.

Compiled output is reproducible and linked without a build ID, so an edit that
leaves the compiled code unchanged, such as a comment, rebuilds to the same
digest and does not restart a stack's guests. cgo names generated symbols
after the contents of files that `import "C"`, so any edit to those files
changes the digest.
Earlier builds remain available by digest. A tagged build can be used directly by a stack, without a
registry:

```yaml
devices:
  simple0:
    image: localhost/simple:dev
```

Like any image reference, an existing device stays pinned to the digest it was
created with when the tag later moves. For continuous local development, use a
`build` declaration instead; see [native devices](native-devices.md). Publish
a local build with `vm device package push sha256:<digest> <registry/repository:tag>`.

`vm device list` shows stack-owned device instances. Use `vm device inspect
<name-or-ID>` to see their port bindings. Both commands default to JSON and accept
`--format text` for a table. A unique ID prefix also selects an instance.

`vm device package list` lists reusable packages. Use `--format json` or
`--json` for complete package metadata. Remote listing takes one
device repository; it does not enumerate all repositories in an NVCR namespace.
Registry hosts must be explicit. Remote listing reads manifests and metadata
without downloading library layers.

Pull and push print a manifest digest. A pull from a multi-platform release
prints the selected platform's manifest digest. That digest can be pulled
directly for reproducible deployment. Pull explicitly refreshes a local reference;
previous content remains available by digest. Push refuses to change an existing
tag unless `--replace` is provided. Publishing identical content is idempotent.

## Publisher input

A single-platform package directory contains `package.json` and `device.so`.
Only the shared library is included in the layer; source files, peer identities,
and stack configuration are not uploaded. A multi-platform release directory
contains one package directory per host platform, for example:

```text
release/simple/
  linux-amd64/package.json
  linux-amd64/device.so
  linux-arm64/package.json
  linux-arm64/device.so
```

Publish the parent directory in one operation to create an OCI image index.
All variants must describe the same device release and native ABI. Library
digests and minimum libc versions may differ by platform. The publisher is
responsible for testing the declared QEMU/frontend and libc compatibility.

Example metadata (replace the library digest and size with the compiled file's
SHA-256 and byte count):

```json
{
  "schema": "vm.device/registry/v1",
  "name": "simple",
  "version": "1.0.0",
  "platform": {"os": "linux", "architecture": "amd64", "variant": "v1"},
  "runtime": {
    "native_abi": 2,
    "frontend": "vmctl-pci-v2",
    "qemu_versions": ["10.2.4"]
  },
  "libc": {"name": "glibc", "minimum_version": "2.35"},
  "guest_architectures": ["x86_64"],
  "guest_machines": ["q35"],
  "device": {
    "abi": 2,
    "name": "simple",
    "ports": {
      "left": {
        "pci": {"vendor_id": 4660, "device_id": 4592, "class_id": 2176, "revision": 255},
        "bars": [4096]
      },
      "right": {
        "pci": {"vendor_id": 4660, "device_id": 4592, "class_id": 2176, "revision": 255},
        "bars": [4096]
      }
    }
  },
  "library": {"digest": "sha256:<compiled-library-sha256>", "size": 123456}
}
```

The first package schema supports Linux amd64 with baseline v1 and Linux arm64
with baseline v8. Host architecture describes the machine running QEMU, while
guest architecture describes the emulated system. Packages may declare
x86_64 q35 guests, aarch64 virt guests, or both. The existing
`guest_architectures` and `guest_machines` arrays are sets of supported names;
only these two architecture/machine pairs are valid. Startup checks the selected
guest against the pinned package, including on restart. Existing x86-only
packages keep their declared support. Device release versions, native ABI
versions, and QEMU versions have separate meanings.

The ABI 2 device descriptor maps one or more port names to PCI interfaces or
chip power endpoints. Each PCI port declares its own identity and one to six
contiguous memory BAR sizes; a chip endpoint has no PCI function or BARs.
The model receives the BAR index on every read and write. All platform variants
of one release must agree on every port's PCI identity and ordered BAR layout.
The native frontend checks the library's ABI before invoking its model callbacks.
See [native devices](native-devices.md) for field meanings and size limits.

Pull validates the schema, ABI declaration, host platform, manifest/config/layer
digests, library digest and size, and the library's ELF architecture. It does not
load or execute the library or inspect the installed QEMU runtime.

Before starting a VM with an image-backed device, `vm` reads the version of the
QEMU executable selected for that guest architecture. It uses the managed native
runtime installed by `vm host setup --apply --native-devices` when present, or
the daemon's PATH otherwise. If
it is absent from the image's `runtime.qemu_versions` list, `vm` warns with the
machine, device, pinned image digest, required versions, and selected version.
The mismatch does not block startup. A matching version produces no warning.
This check also runs on restart and restart recovery, and uses the device's
pinned image metadata even if its registry tag has since changed. Background
recovery writes warnings to the daemon log.

The check compares exact versions, including patch and prerelease versions;
distribution details in parentheses in the QEMU version banner are ignored.
An unavailable or unrecognized QEMU version is an inspection error. Source-built
devices have no image version requirements and do not run this check. The check
does not verify the frontend or libc dependencies: standard QEMU does not
provide `vmctl-pci`, even when its version matches.

## Storage and interruption recovery

Packages live in the selected state directory's `device-packages` cache, keyed
by immutable manifest digest. Packages become visible only after their files
have been verified and durably published. Incomplete installation directories
are removed under the package cache claim when the next local package operation
runs. A crash after content publication but before reference publication leaves
a complete package discoverable by digest; pulling again repairs the reference.

Local listing works offline. The cache is independent of stack instance teardown.

## Use an image in a stack

```yaml
version: "0.5"
name: lab
devices:
  simple0:
    image: nvcr.io/<org>/<team>/device-simple:1.0.0
vms:
  host0:
    image: my-vm-image
    devices:
      doorbell:
        source: simple0
        port: left
```

Each device requires exactly one of `image` or `build`. A `build` declaration
is built into this cache by every `vm stack build` and `vm stack up`, reusing
the cached package when its inputs are unchanged, and a changed build output is applied like the image update
described below. VM attachments use `source` to select a declaration; their
shape is unchanged.

`vm stack build` and `vm stack up` resolve the host platform's cached package,
pulling it if absent. They validate the package before registering the device
and check attachment ports against its descriptor. Image consumption does not
compile source. Configuration-only validation checks the reference syntax
without contacting the registry.

The device identity saves the selected platform manifest digest, visible in
`vm device inspect`. Existing instances retain that digest when a registry tag
moves, including after `vm device package pull` refreshes the local reference. Use an
explicit digest in YAML for reproducible creation on other hosts.

To update an existing device, change its YAML `image` reference to another tag
or digest and run `vm stack up`:

```yaml
devices:
  simple0:
    image: nvcr.io/<org>/<team>/device-simple:2.0.0
```

The replacement is verified before guests stop. Its device descriptor must
match the existing one, including ports, PCI interfaces, and filesystem support.
All attached running or frozen guests stop before the package switches, then
restart once in dependency order. Interactive use asks for restart confirmation;
non-interactive use requires `vm stack up --force`. Device identities, peer
credentials, bindings, persistent device files, and VM disks are preserved.
Changing only the reference to the same package requires no restart.
`stack build` caches a replacement without applying it to an existing device.

Every attached machine must still appear in the stack file. If a stop fails,
the saved packages remain unchanged. If startup fails after the atomic package
switch, the replacement stays pinned. Correct the reported failure and rerun
`vm stack up` to resume. Updates do not automatically roll back guest state.

An unchanged mutable tag remains pinned. To adopt newer content under that same
reference, pull it, run `vm stack down`, then build or apply the stack again.
Teardown removes instance identities and bindings; it keeps cached packages.
Cached identities work offline, and a missing package cache is restored by its
saved digest rather than the current tag.

## OCI representation

The artifact uses `application/vnd.oci.image.manifest.v1+json`, with artifact type
`application/vnd.vmctl.device.v1`, config type
`application/vnd.vmctl.device.config.v1+json`, and one zstd tar layer of type
`application/vnd.vmctl.device.layer.v1.tar+zstd`. The layer contains exactly one
regular `device.so` file. Multi-platform releases use an OCI image index with
OS, architecture, and CPU variant on each child descriptor.

Readers also accept existing `application/vnd.vmctl.device.layer.v1.tar+gzip`
packages. New writes use the shared [compression settings](project-config.md#compression).
Compression changes the OCI blob and manifest digests, not the device library
bytes or its library digest.

Devices may declare `filesystem: true` in their device descriptor to obtain the
[vmd filesystem capability](device-filesystem.md). This declaration is shared
across all platform variants and does not change the stack YAML schema.

Packages with an I²C target port require the `+i2c-v1` native frontend capability.
The SDK exports the synchronous transaction callback in addition to the
existing ABI 2 open, reset, and close symbols. Older ABI 2 descriptors omit
the optional `i2c` property and retain their original frontend requirements.
See [device setup and attachment](device-interfaces.md#i²c-targets).

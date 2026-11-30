<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# QCOW image layers

Vmctl builds and transfers immutable QCOW chains with a Docker-like name and
registry workflow. A build either creates a root image or creates one writable
QCOW layer whose backing file is an existing managed image:

```sh
vm image build -t system/base ./base
vm image build -t applications/web --from system/base ./web
vm image layers applications/web
```

`vm build` remains a compatible top-level spelling of `vm image build`.

A longer chain repeats the same relationship. In this example,
`applications/site` extends `applications/web`, which extends `system/base`.
Each child's QCOW backing file points to its immediate parent; the root has
no backing file.

![A three-layer QCOW chain in root-to-child order: system/base, applications/web, and applications/site. The site's backing file points to web, and web's backing file points to base. The root base disk has no backing file. Each child stores its own changes and reads unchanged blocks through its parent.](diagrams/qcow-backing-chain.svg)

## Capture a running VM

Capture a point-in-time root disk layer and publish it with the normal registry
workflow:

```sh
vm image capture -t applications/saved my-machine
vm image layers applications/saved
vm image push applications/saved registry.example.com/team/saved:latest
```

The machine must be running or frozen and have a managed QCOW2 backing image.
Capture pins the exact immutable image hash recorded when the machine was
created, even if its original image tag now selects another version. The new
layer uses that hash as its `parentHash`; push includes the complete ancestor
chain, so pull does not need to discover external parents.

QEMU copies the root disk at a point in time while the machine remains in its
existing power state. Lifecycle changes are serialized with capture. This is
a crash-consistent disk image: flush or quiesce applications beforehand when
application consistency is required. RAM, attached volumes, config drives,
and device state are not captured. Files already written to the root disk,
including machine-specific configuration and credentials, are retained.

The captured image retains the machine's architecture, CPU model, CPU and
memory defaults, SSH user, and image probe registration. It has no Packer
build-cache metadata. It can be launched, used as a build parent, exported,
or pushed like a built image. Repeated captures remain children of the VM's
original immutable parent.

On failure, capture does not publish a local tag. It retains its private
staging directory and reports its location because a disconnected QEMU job
may still own the output file. Remove that directory only after confirming
the source VM has stopped. A cleanup failure after successful publication
is reported separately and the published image remains available.

## Build cache

Builds are only hermetic if you only reference files within your build directory.
Core hashes the selected build directory; planner metadata for other paths does
not extend that cache key. Stage every consumed source, script, configuration,
and imported artifact inside `build/` before invoking `vm image build`. Compile
image-owned binaries inside the recipe after cache lookup. Explicit managed
parents remain dependencies and must be built or pulled first.

Every successful build records a `vm.image.build-input/v1` JSON payload on the
new image version. Its cache key covers the content, relative path, and mode of
each regular file in the selected build directory, excluding generated
`output/` directories. It also covers non-secret build arguments, the managed
SSH public key injected into the guest, and the selected parent's immutable
output image hash. Argument values are retained only as SHA-256 digests in the
metadata.

When the current local image at the requested tag has the same build-input
hash and an intact image chain, `vm image build` returns that image without
running Packer or creating another image version. A change to a parent image's
output therefore invalidates its children even when their own files are
unchanged. Use `--no-cache` to force the requested build:

```sh
vm image build --no-cache -t applications/web --from system/base ./web
```

Imported and pulled images retain build-input metadata, so they can satisfy a
later local build at the same tag. Older images without this metadata remain
usable but cannot produce a cache hit and are rebuilt once.

## Local image tags

Create another local name for an image with the Docker-style top-level command
or its grouped equivalent:

```sh
vm tag applications/web releases/web
vm image tag sha256:0123456789abcdef releases/web
```

The source accepts an image name or unique hash prefix. Tagging is a catalog
operation: it reuses the immutable source artifact instead of copying its disk
data. If the target name already exists, the command creates its next version
and moves the current pointer; existing machines remain pinned to the version
they were created from. Reapplying a target that already selects the source
artifact is a no-op. Both command forms print the selected full image hash.

`--from` accepts the same exact image name, full SHA-256 hash, or unique hash
prefix as other image commands. The selected parent is resolved once before
Packer starts. It must be a state-owned QCOW2 artifact with an intact complete
parent chain and the same architecture as the child.

`vm image layers <name-or-hash>` prints the full immutable hash for each layer
from the root through the selected top image, one per line. This makes the
resolved chain directly inspectable without exporting its disk payloads.

A Packer recipe can own the direct parent instead of requiring `--from`:

```hcl
locals {
  vm_from = "system/base"
}
```

Vmctl inspects that local through Packer before the build. The value names an
image in the selected local catalog; it is not a path or registry reference.
If it is absent, Vmctl stops with build-or-pull guidance. It never searches for
a recipe, recursively builds the parent, or pulls it automatically. Supplying
both `local.vm_from` and `--from` is an error because a build must have one
source of truth.

Both format-0.1 image declarations and format-0.2 inline image builds can point
at recipes that declare `local.vm_from`, but their parent must already exist in
the catalog. Format 0.2 `build.args` uses the same validation and typed Packer
variable path as direct `--arg` values.

## Packer contract

Packer remains the image authoring backend. A child-aware `Image.pkr.hcl`
declares the values supplied by `vm` and configures the QEMU builder to use the
selected disk as a backing file:

```hcl
locals {
  vm_from = "system/base"
}

variable "vm_parent_url" {
  type = string
}

variable "vm_parent_checksum" {
  type = string
}

variable "vm_parent_virtual_size_bytes" {
  type = string
}

source "qemu" "child" {
  iso_url          = var.vm_parent_url
  iso_checksum     = var.vm_parent_checksum
  disk_image       = true
  format           = "qcow2"
  use_backing_file = true
  disk_size        = "12G"
  skip_compaction  = true

  # accelerator, communicator, SSH, shutdown, and output settings omitted
}
```

The reserved local must resolve to one non-empty string. A root recipe omits
it. Vmctl uses `packer inspect -machine-readable` through its typed Packer
client, so Vmctl does not parse or partially implement HCL itself.

A recipe may set `local.vm_cpu_model` to the QEMU CPU expression required when
running the image. A child that omits this value
inherits the parent's effective CPU model; a child that sets it replaces the
parent value. The resulting effective value is part of image identity.

## Build arguments

Both image-build spellings accept repeatable non-secret Packer variables:

```sh
vm image build -t site/web \
  --arg RELEASE=stable \
  --arg FEATURE_SET=minimal \
  ./web
```

Each entry is split at its first `=`; empty values are valid. Names must use
ASCII letters, digits, and underscores, start with a letter or underscore, and
must not begin with the reserved `vm_` prefix. Duplicate and malformed names
are rejected before Packer starts. Values reach Packer as sorted `PKR_VAR_*`
environment entries, not as shell fragments, and diagnostics name only the
argument key. Command-line values may remain in shell history, so this surface
is not a secret-input mechanism.

Build-input metadata persists argument names and SHA-256 digests of their
values in the image catalog and transfer metadata, including OCI config labels.
It does not persist plaintext argument values. Stack arguments also remain
visible in operator-owned YAML and normalized `stack config` output. The
resulting disk bytes contribute to the immutable artifact digest.

The checked-in [`library`](../library/README.md) demonstrates explicit root and
capability build order with Ubuntu, BMC, DHCP, DPU, NAT, NICo, and PXE. Every
publishable recipe owns `local.vm_name` and may own one `local.vm_from`; the
library builder uses that parent metadata to calculate fixed CI layers. The
amd64 BMC layer contains Podman, inert `bmc-mock` service packaging, and the
virsh-to-vmd Go power shim. The arm64 DPU layer contains Podman, Open vSwitch,
TLS tooling, TPM2 userspace libraries,
NICo agent launcher units, and the independent NVUE/flint QEMU shims. Derived
images retain ownership of site trust, agent payload references, credentials,
control-plane defaults, service enablement, and network topology.

The checksum covers the exact parent file presented to Packer. For a parent
that is itself layered, Vmctl prepares a temporary self-resolving copy of its
top QCOW header so Packer's cache cannot disconnect the lower chain. After the
build, Vmctl verifies that Packer used that exact file and rewrites only the
child QCOW backing-file header to the canonical state-relative reference. It
does not calculate a filesystem diff, copy changed files, or flatten the disk.
QCOW2 owns allocation and capture of sectors written by the build VM.

A scratch template continues to use its own installation media and must
produce a standalone disk. A scratch build that returns a disk with a backing
file is rejected; a `--from` build that returns a standalone disk or a disk
backed by anything other than the selected parent is also rejected.

## Virtual and guest disk sizes

The QCOW virtual size is read from the disk header and stored independently
from the layer file's byte length. A child may increase virtual capacity by any
amount supported by QCOW and the host. It may not report a virtual size smaller
than its parent.

Vmctl deliberately does not interpret or mutate partition tables, ext
superblocks, LVM metadata, or other guest filesystem structures. Increasing
`disk_size` changes virtual block-device capacity; the Packer provisioning in
the child build is responsible for growing or otherwise updating every guest
disk structure that should consume that capacity. A guest may also leave some
new capacity unallocated intentionally.

## Identity, storage, and retention

New images use identity version 5 and the zero-block-aware content digest
specified in [image transfer](image-transfer.md#disk-content-digest).
Identity version 4 introduced the effective CPU model to the layer content digest,
parent hash, virtual size, format, architecture, other runtime defaults, SSH
user, and probe registration covered by identity version 3. A child build that
omits `local.vm_cpu_model` inherits its parent's value before its identity is
calculated; an explicit value replaces it. Image identity continues to exclude
local names, version counters, timestamps, paths, and database IDs. Existing
identity-version-2 and identity-version-3 artifacts retain their hashes and
remain valid parents. Migrated identity-version-1 records remain locally
readable but must be rebuilt before they can be selected as a layered parent.

Each immutable artifact row records at most one parent hash. The restrictive
self-reference retains an ancestor while any child exists, even if every local
name for that ancestor has been deleted. Removing a top layer reclaims
unreferenced leaves and then walks toward the root until it reaches a named,
machine-pinned, or child-referenced artifact. A machine pins its selected top
version; startup verifies every stored layer in the resulting root-to-top
chain.

State-owned paths use one sibling directory per artifact hash. A child backing
header therefore has the portable form:

```text
../<parent-sha256-without-prefix>/disk.qcow2
```

This relative layout is preserved by local import/export and registry pull.

## Transfer model

The `vm.image/v2` local bundle begins with a strict bounded `manifest.json`,
followed by one deterministic layer entry for every artifact in root-to-top
order. The manifest records the ordered hashes, parent edges, virtual sizes,
functional metadata, exact payload sizes, and content digests. Import verifies
the entire envelope and each QCOW backing reference before it publishes any
local name.

`vm image export --flatten` is the explicit exception to chain-preserving
transfer. It converts the selected top through its verified local backing
chain into one standalone sparse QCOW2, verifies that the result has no
backing file and the same virtual size, and emits a one-layer bundle with a
new parentless identity. The derived image is temporary export state and is
not added to the local catalog.

An OCI push emits the registry-v3 envelope. A QCOW artifact at or below 4 GiB
uses one standard deterministic gzip/tar OCI blob; a larger artifact uses
ordered transport-only part blobs with at most 4 GiB of contiguous QCOW
payload each. These blobs do not become local image layers: pull reconstructs
one disk per logical record, so hashes, parent edges, runtime backing files,
and `vm image layers` output retain the original root-to-top chain. For
example, logical payloads `[base, 4 GiB + 1 byte, 4 GiB]` have physical blob
counts `[1, 2, 1]` but still import as three VM layers.

The portable chain manifest is stored in the OCI config under neutral
`io.vm.*` labels. Push and pull use four-job physical-blob pools, so parts of a
single large layer transfer concurrently while existing blobs remain
de-duplicated. Push uses the same bound when it validates independent local
layers and prepares blob archives. Pull validates descriptor digests, config
DiffIDs, part order, chain order, artifact identities, and reconstructed disk
content before local publication.

New metadata never includes an author field, host username, state path, Packer
cache path, or build checkout path. Older single-layer `.vmi` and registry
objects, local `vm.image/v2` bundles, and registry-v2 chain objects remain
pull-compatible. New local exports use `vm.image/v2`; every new registry push
uses `vm.image/registry/v3`.

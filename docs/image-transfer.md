<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Local image transfer

`vm image save` writes a local image to a `.vmi` archive. On the receiving
host, use `vm image load` to add it to the local catalog. These commands are
aliases for `vm image export` and `vm image import` and accept the same flags.

```sh
vm image save applications/web --output web.vmi
vm image load web.vmi --tag applications/web
```

Use export and import when moving an image between Vmctl state directories or
hosts. The receiving host can import and launch the image without Packer.
By default, export preserves the image's complete parent chain. With
`--flatten`, it creates one standalone, bootable QCOW2 disk that can be
imported and launched as a prebuilt image.

The flattened export contains a standalone QCOW2 disk. To serve it as a raw
disk for iPXE HTTP SAN boot:

```sh
vm image export <name-or-hash> --flatten --output ./file.vmi
mkdir ./image
tar -xf ./file.vmi -C ./image
disk=$(find ./image/layers -name disk.qcow2 -print -quit)
qemu-img convert -f qcow2 -O raw "$disk" ./disk.raw
```

Serve `disk.raw` over HTTP; the server must support range requests. The
[Four-VM PXE lab](user/examples/pxe.md) demonstrates network booting an Ubuntu
installer to install onto a blank disk.

By default, exporting a layered QCOW2 preserves its complete immutable backing
chain. `--flatten` instead resolves and verifies that chain, converts it into
one standalone sparse QCOW2, and exports a one-layer artifact with no parent.
The derived disk retains the source virtual size, architecture, CPU and memory
defaults, network-boot behavior, SSH user, and probe configuration. Its disk
digest and parentless image identity are newly calculated, so the command
prints a different image hash without registering that derived image in the
local catalog. This also works with `--output -`; Vmctl uses temporary private
storage beneath the selected state directory so the new manifest identity is
known before streaming begins.

## Cross-host image sharing

Each Vmctl daemon manages VMs on one host. Paired networks can connect VMs
across hosts, but image catalogs remain local to each host, and scheduling
workloads across hosts requires an external scheduler. To transfer a layered
image, `vm image export` includes the selected image and its complete parent
chain by default; `vm image import` restores that chain to the receiving host's
local catalog. Add `--flatten` to export the selected image as one standalone,
bootable disk instead.

The Vmctl daemon can also run in a container and be scheduled across hosts with
Kubernetes; see [Running vm in Kubernetes](running-vmctl-in-k8s.md). These
deployment patterns are outside the scope of these guides. [Open an issue](https://github.com/NVIDIA-dev/vmctl/issues/new)
if you would like more guidance or want to contribute.

## Import/Export paths

An output path or input path of `-` streams the artifact through standard
output or standard input. A streamed export writes no status text to standard
output. File exports are published with owner-only permissions and never
overwrite an existing destination.

## Image identity

An image's SHA-256 identity covers its disk content digest, parent hash, QCOW
virtual size, disk format, architecture, CPU model and defaults, network-boot
behavior, SSH user, and probe registration. Image names, timestamps, paths, and
internal database IDs do not affect identity.

Images with identical disk bytes and functional metadata share one hash and one
immutable stored disk. Machines pin the image hash resolved when they are
created.

See [image-layering.md](image-layering.md) for the build and retention
contract.

Hash calculation takes advantage of sparse disk content to avoid reads becoming
the bottleneck during checksum verification.

## Artifact envelope

A new `.vmi` file is a zstd-compressed tar stream containing regular files in
this exact order:

1. `manifest.json`, a strict `vm.image/v2` manifest bounded to 1 MiB.
2. One `layers/<hash>/disk.<format>` payload per immutable artifact, ordered
   from the root through the selected top layer.

Writers use the shared [compression settings](project-config.md#compression).
Readers continue to accept gzip-compressed `.vmi` files and OCI layers. New OCI
image blobs declare `application/vnd.oci.image.layer.v1.tar+zstd`; legacy blobs
declare `application/vnd.oci.image.layer.v1.tar+gzip`. Disk format and image
content identity remain independent of transport compression.

The importer rejects unknown manifest fields, unsupported schemas, malformed
digests, invalid metadata, unexpected archive entries,
truncation, size disagreement, disk-digest disagreement, and identity-hash
disagreement. A layered import also rejects missing, reordered, cyclic, or
shrinking parent edges and QCOW headers that resolve outside the extracted
chain. It writes into owner-only temporary storage beneath the selected state
directory, installs missing ancestors by content hash, and publishes the local
name only after all verification succeeds.

The importer continues to accept the legacy single-disk `vm.image/v1`
envelope. New exports always use `vm.image/v2`.

The source provenance in a new envelope includes validated build-input
metadata when it is available on the selected image version. A normal export
and import preserve it. A flattened export clears it because the derived
parentless disk no longer represents the original layered build inputs.

## Import naming

Without `--tag`, import uses the source name recorded as provenance in the
manifest. The receiving host allocates version numbers locally and records the
import time as the new version's displayed creation timestamp; source name,
version, and timestamp do not affect identity.

Importing the artifact already selected by a name is idempotent. If the name
currently selects a different hash, import stops without mutation unless
`--replace` is present. Replacement adds the next version and advances the
name; it does not overwrite or delete history.

Different names and versions may reference the same artifact. Deleting a name
removes all versions of that name and reclaims only artifacts no longer
referenced. Deleting by hash selects every name version backed by that shared
artifact, subject to the ordinary dependent-machine refusal and `--force`
rules.

Image transfer preserves the guest disk exactly, including authorized SSH keys
or other host-specific guest configuration baked into it. A receiving host can
launch the image without build tooling, but interactive access still requires
an identity the guest already trusts or an image-provided first-boot mechanism
that installs a receiving-host identity. Registry transfer does not rewrite the
guest filesystem.

## OCI registries

A Docker-compatible OCI Distribution registry can store the same immutable
image chain. To push a local image under a registry tag, tag it once and push
using that name.

```sh
printf '%s' "$REGISTRY_TOKEN" |
  vm login registry.example.com --username "$REGISTRY_USER" --password-stdin

vm image tag applications/web registry.example.com/team/web:v1
vm push registry.example.com/team/web:v1
vm image inspect registry.example.com/team/web:v1
vm image inspect --remote registry.example.com/team/web:v1
```

`vm image push` and `vm push` accept the same arguments. To publish from a
different local name or an image hash, supply the source and destination.

```sh
vm image push applications/web registry.example.com/team/image:v1
vm image pull registry.example.com/team/image:v1 --tag applications/downloaded
vm image pull registry.example.com/team/image # uses :latest
vm image pull "registry.example.com/team/image@$MANIFEST_DIGEST"
vm image logout registry.example.com
```

The nearest project configuration can supply a default registry host:

```yaml
# .vm.cfg
default-registry: registry.example.com
```

With that setting, `vm image pull team/image` resolves to
`registry.example.com/team/image:latest`, and `vm push team/image` publishes
the local tag `team/image` to that destination. An explicit registry always wins.
Without the setting, registry hosts remain explicit and Vmctl does not infer
Docker Hub. A push or pull reference without a tag or digest uses the `latest`
tag. Push refuses to move an existing remote tag to a different manifest unless
`--replace` is supplied. Pull uses the final repository component as its local
name unless `--tag` is supplied; an existing local name similarly requires
`--replace` before it advances to a different artifact.

`vm image inspect <name-or-hash>` looks in the local catalog first. Its JSON
includes the local tag, version, immutable image hash, disk path, architecture,
and configured CPU and memory. A unique hash prefix also selects a local image.
The `sha256:` prefix restricts a hexadecimal hash lookup to the local catalog.
If the image is absent locally and the name resolves to a registry reference,
the command inspects the remote image. Use `--remote` to inspect the registry
even when a local tag has the same name.

Remote inspection reads the OCI manifest and config. Its JSON includes the
immutable VM output hash, OCI manifest digest, physical blob descriptors,
architecture, and build-input metadata when the image was
built by a compatible `vm`. This permits cache decisions without downloading
the image layers. Legacy registry objects remain inspectable but have no
build-input metadata.

`vm login` and `vm image login` contact the registry before saving credentials.
A rejected login preserves any previously saved credential. Registries that
allow anonymous access to their v2 endpoint can accept the login without
challenging the credentials. Each push or pull checks repository permissions.
Credentials are stored outside SQLite in
`${XDG_CONFIG_HOME:-$HOME/.config}/vm/registry-auth.json`, with owner-only file
and directory permissions. The file is protected by filesystem permissions,
not encryption. If no `vm` credential exists for a registry, the client also
uses the standard Docker or Podman credential configuration and configured
credential helpers. `vm image logout` removes only the credential stored by
`vm`; it does not modify Docker or Podman configuration.

HTTPS is required for remote registries. Plain HTTP is accepted only for an
explicit loopback registry, supporting local integration and development.
Progress messages go to stderr; successful push and pull identifiers go to
stdout. Registry errors and debug artifacts never render credential values.

<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Build and reuse images

An image is a reusable base for machines. Building it once lets multiple stacks
use the same prepared operating system or service. Each machine has its own
writable disk on top of the image.

Run these commands from the Vmctl repository root.

## Build images declared by a stack

```sh
vm stack build -f examples/port-publish/vm.yaml
vm image list
```

The stack owns the build request. Its recipe path is resolved relative to the
stack file. Repeating the build reuses matching cached inputs.

## Build a reusable base image

The multi-machine getting-started lab uses a shared Ubuntu root:

```sh
vm image build \
  -t library/ubuntu-26.04-amd64:latest \
  library/roots/ubuntu-26.04-amd64/build
vm image layers library/ubuntu-26.04-amd64:latest
```

The first command builds and tags the root image. The second shows its layers.
NAT and DHCP recipes can then build child layers from that root:

```sh
vm stack up --build -f examples/getting-started/stack.yaml
```

Each child is a QCOW2 layer backed by its parent. `vm image layers` lists the
QCOW2 layers from the root image through the selected image. A Packer recipe
can name its parent with the `local.vm_from` local:

```hcl
locals {
  vm_from = "library/ubuntu-26.04-amd64:latest"
}
```

Like Docker's `FROM`, `local.vm_from` selects the base image for the build. The
parent must already exist in the local catalog; Vmctl does not recursively
build or pull a missing parent. See [image layering](../image-layering.md) for
the full Packer contract.

When stored in an OCI registry, a QCOW2 layer larger than 4 GiB is split into
ordered transport blobs of up to 4 GiB each. These blobs are slices of one
logical image layer, not separate Vmctl layers. Pull reconstructs the original
QCOW2 layer and its parent chain.

Follow
[Your first lab](../../GETTING_STARTED.md) for verification and use:

```sh
vm stack down -f examples/getting-started/stack.yaml
```

to remove that lab while retaining its built images.

## Reuse and transfer

Keep the build cache enabled for routine builds. Check the reported input or
missing-parent error before forcing a rebuild. Use the
[image transfer guide](../image-transfer.md) when another host needs the image.

See [image layering](../image-layering.md) for identity, sizing, retention,
and cache behavior.

To see this in practice, see the [MicroK8s extension lab](examples/microk8s.md).

## Layer read performance

We have experimented with collapsing image layers at launch time to improve
read speed, but have not found much improvement in practice. Open an issue if
you would like to discuss this further.

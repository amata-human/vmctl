<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Documentation

This directory contains accepted product and engineering contracts. Runnable
example-specific instructions stay beside their examples; active planning is
tracked in project issues.

Checkout builds print version `1.0.0-dev`, are MIT licensed, and have
defined compatibility, artifact, and provenance contracts. Release builds
replace that marker with the exact tag version. One prerelease revision must
still complete clean-host qualification before publication; the remaining
gates are tracked in project issues.

## User documentation site

Read the [user guides](user/index.md) or build the core Sphinx site locally:

```sh
just sphinx-deps
just sphinx-serve
```

Open http://127.0.0.1:8000/. See [building documentation](building.md) for
requirements, static output, and content ownership. This build uses only the
core checkout; the combined site and Fern integration live separately.

## Lab and resource model

- [Lab model](lab-model.md): the operator-facing lab concept, host-local
  ownership, architecture-native placement, and cross-host boundary.
- [Design contract](design.md): lab and product shape, networking, images, process
  boundaries, and mutation rules.
- [Canonical machine specification](machine-specification.md): effective
  machine inputs, precedence, persistence, and drift comparison.
- [Stack file specification](stack-file-specification.md): normative format
  0.1 through 0.6 fields, defaults, validation, and compatibility.
- [YAML stacks](yaml-stacks.md): stack lifecycle and operator workflows.
- [Project configuration](project-config.md): repository-local state defaults.
- [State migrations](state-migrations.md): internal SQLite upgrade and
  automatic rollback-point contract.
- [Version 1 compatibility and support](compatibility.md): stable surfaces,
  host tiers, upgrade, and rollback promises.

## Host and runtime capabilities

- [Host setup](host-setup.md) and [development AppArmor](development-apparmor.md)
  cover supported installation and privilege boundaries.
- [User runtime daemon](runtime-daemon.md) covers service registration,
  command transport, local authorization, process lifetime, and recovery.
- [Guest environment](guest-environment.md) covers first-boot runtime values.
- [Device packages](device-packages.md) covers building and transferring native
  device artifacts; [firmware packages](firmware-packages.md) covers boot firmware.
- [Virtual media](virtual-media.md) and [BMC media boot once](bmc-media-boot-once.md)
  cover removable media and target-scoped boot selection.
- [BMC TPM clear](bmc-tpm-clear.md) covers bound-host clear requests, cold-start
  execution, retry diagnostics, and checkpoint preservation.
- [Native devices prototype](native-devices.md) covers Go PCI models,
  VM-owned bindings, and authorized cross-host peers.
- [Device interfaces](device-interfaces.md) covers declared register regions,
  DMA, MSI-X, and SR-IOV. The [standalone mlx5 example](../devices/mlx5/standalone/README.md)
  demonstrates stock-driver PF/VF traffic through DPU forwarding.
- [Readiness and health](health-probes.md) covers probe registration,
  transports, and observations.
- [Port publishing](port-publishing.md), [network exports](network-exports.md),
  [managed network links](network-links.md),
  [dynamic network attachments](dynamic-network-attachments.md), and
  [cross-host lab networks](cross-node-networks.md) cover machine, host, and
  heterogeneous-lab connectivity.
- [Running `vm` in Kubernetes](running-vmctl-in-k8s.md) defines the node-local,
  non-`hostNetwork` Multus topology for a multi-VM runtime pod beside NICo.
- [Image transfer](image-transfer.md) covers local `.vmi` artifacts and OCI
  registries.
- [QCOW image layers](image-layering.md) covers parent-aware Packer builds,
  virtual sizing, reference retention, and parallel registry layers.
- [Reusable library builds](reusable-library.md) defines build-directory
  discovery, single-parent graph layers, publication, and acceptance metadata.

## Reliability and development

- [Application service boundary](application-services.md) defines ownership,
  per-invocation composition, typed operations, and the future SDK boundary.
- [Operations and recovery](operations.md) defines validation, effect,
  compensation, retry, and observation rules.
- [Error handling](error-handling.md) and
  [subcommand debug logs](subcommand-debug-logs.md) define user-facing
  diagnostics, sensitive failure artifacts, and cleanup with `vm system prune`.
- [Testing](testing.md) defines test layers and required verification.
- The root [release process](../RELEASE.md) defines reproducible archives,
  provenance attestations, and the exact core release gate.

## Accepted examples

- [Simple PXE acceptance](simple-pxe-acceptance.md)

These documents record accepted behavior; they are not a complete example
catalog. Browse [examples/](../examples/) for maintained runnable examples, including
smaller image-only and focused demonstrations.

The root [README](../README.md) gives the product overview and
[Getting Started](../GETTING_STARTED.md) is the primary hands-on walkthrough.

- [Device filesystem](device-filesystem.md) defines the permitted vmd storage API
  and its per-device lifetime.

- [Device setup and attachment](device-interfaces.md)

## YAML schema

The [YAML schema documentation](schema/index.md) is generated from the YAML sources.
It includes the [field reference](schema/reference/index.md),
[examples](schema/examples/index.md), and [editor setup](schema/sources.md).
For authoring and build commands, see the [source guide](../schema/README.md).

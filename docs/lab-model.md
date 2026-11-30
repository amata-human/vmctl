<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Lab model

Vmctl is a local-first lab infrastructure tool for building reproducible
multi-machine environments directly on QEMU. Virtual machines are the
execution primitive; the operator-facing goal is the lab: images, machines,
flat L2 networks, services, readiness, and explicit cross-host connections
composed into one environment.

`lab` is product vocabulary, not a new durable resource. There is no global
lab record, `vm lab` command, or lab field in stack YAML. The existing
resources keep their current ownership and lifecycle:

- a host is one Linux execution environment running QEMU and its per-user
  `vm daemon`;
- a state directory is the host-local ownership boundary for images, machines,
  networks, pairs, and runtime assets;
- a project uses `.vm.cfg` or `--state-dir` to select one state directory;
- a stack is a finite declarative grouping of images, networks, and machines
  within that state directory; and
- a network pair explicitly joins one managed network on one host to one
  managed network on a second host.

A small lab commonly fits in one project and one stack. A larger lab can use
multiple stacks, and a heterogeneous lab uses independently managed state on
each host. Vmctl does not synchronize state directories, schedule machines,
migrate guests, or infer placement from image architecture. The operator
chooses which stack or machine runs on each host.

## Architecture-native hosts

The preferred heterogeneous workflow keeps each workload on matching hardware:
run aarch64 guests on an arm64 host and x86_64 guests on an amd64 host. Native
guests use KVM when it is available; cross-ISA execution remains available
through QEMU software emulation but is slower.

Selected networks can then be paired over WireGuard and VXLAN:

```text
arm64 lab host                         amd64 lab host
  aarch64 VMs                            x86_64 VMs
       |                                      |
  managed network  <== WireGuard/VXLAN ==>  managed network
                    one guest-visible L2
```

Guests attached to the paired networks exchange ordinary Ethernet frames.
DHCP, ARP, broadcast, and non-IP traffic cross the pair, so the host and
architecture boundary is absent from the guest network model. Guest services
still provide addressing, routing, DNS, PXE, and NAT; pairing adds none of
those services.

## Current cross-host boundary

Pairing is deliberately explicit to the operator and transparent to the
guest. Its current boundary is:

- exactly two hosts participate in one pair;
- one pair joins exactly one local network to one remote network;
- the two local network names may differ, but their MTUs must match;
- pair state and private keys remain local to each host;
- stack YAML contains no pairing or placement metadata; and
- pairing provides connectivity, not a scheduler, global control plane,
  storage replication, image distribution, or VM migration.

The [cross-host network guide](cross-node-networks.md) defines the pairing
workflow. The [YAML stack guide](yaml-stacks.md) defines each host-local
declarative deployment, and [image transfer](image-transfer.md) covers moving
immutable images between independently managed catalogs.

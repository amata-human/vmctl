<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# ToR capability images

`library/tor-arm64:latest` and `library/tor-amd64:latest` install stock Ubuntu
FRRouting, iproute2 and jq on the corresponding Ubuntu 26.04 library root.
FRR (including bgpd) is enabled, IPv4/IPv6 forwarding is persistent, and strict
reverse-path filtering is disabled for routed fabrics. The defaults are
2 vCPUs, 2 GiB RAM and an 8 GiB disk. Builds use native KVM and host CPU.

Networkd preserves routes and nexthop objects installed by FRR across link
reconfiguration and service restarts. Derived images must also give their
port-specific `.network` files precedence over generic runtime networking;
renaming a port does not stop generic rules from matching its alternative names.

The library image has **no site topology**: no BGP ASN, neighbors, interface
names, addresses, tenant VRFs, VNIs, DHCP server or NAT policy. A derived image
owns those choices through normal FRR/network configuration. Root-image
managed SSH identity installation is inherited unchanged. Readiness means the
FRR service is running and responds; it does not claim a fabric peer exists.

Derived images can call `vm-tor-configure-port` by its installed path:

```sh
/usr/local/libexec/vm-tor-configure-port PORT_NAME MAC_ADDRESS MTU
```

The helper discovers a port by MAC, renames it if needed, and brings it up at
the supplied MTU. A missing NIC fails configuration; a present NIC without
carrier is valid. It supplies no names, port count, addresses, BGP policy or
NAT rules. The derived image owns invocation and FRR configuration validation.
Switch readiness must not depend on every port having a connected neighbor.

On an ARM64 host with the matching installed `vm` client and cached Ubuntu root:

```sh
vm image build -t library/tor-arm64:latest library/network/tor/arm64/build
```

Use `amd64` on an x86-64 build host. Build explicitly in parent-first order.
Changing a parent source does not make a child rebuild that parent: rebuild
the parent manually, then its child. Do not change core/builder cache semantics.

A derived deployment can build its own child from the appropriate ToR image and
bake in its BGP configuration and MAC-based uplink setup. The generic parent
installs the packages and reusable port setup, so a child does not install FRR
again. No upstream source is patched.

Each architecture owns a `tests/boots` acceptance case registered in
`library/catalog.yaml`. It checks the parent-layer count, package/service
availability, persistent forwarding settings, absence of site configuration,
FRR service restart, and preservation of foreign routes and nexthops across a
networkd restart. BGP peer and traffic acceptance belongs to the consuming example.

The ARM64 parent and the NICo-derived child passed boot and VM stop/start
checks on Spark on September 9, 2026. On September 20, the ARM64 parent passed
the networkd routing-state acceptance case, and the child passed the example's
dual-uplink BGP and traffic regression across networkd reconfiguration and
restart. On October 7, the AMD64 parent and 32-port NICo child were built and exercised
under nested KVM. All 32 DPU-facing ports enumerated; peers on the first and
last pairs established BGP, and peer removal/return withdrew and restored routes
without restarting the ToR or FRR. Traffic survived networkd reconfiguration
and restart, and both peers passed egress NAT checks. The expanded ARM64 PCI
layout has command-generation coverage; its 32-port guest boot has not yet
been tested on native ARM64.

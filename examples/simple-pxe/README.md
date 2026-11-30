<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Four-VM PXE lab

This single-host lab models its gateway, DHCP, PXE, and workload roles as
ordinary VMs on a flat L2 network. `vm.yaml` uses stack format 0.2 to attach
each build to the VM image that consumes it. The NAT, PXE, and DHCP VMs build
the shared recipes under `library/network/`; the workload keeps its
example-specific blank-disk recipe. The
omitted workload tag normalizes to `simple-pxe/workload`. `run.sh` builds the
required Ubuntu root layer, explicitly builds the stack images, then applies
the four detached VM runs. Run it on a host with usable `/dev/kvm`. The
implicit `default` network is a pure L2 bridge. The gateway is its only member
with host-provided egress; DHCP, DNS forwarding, TFTP, HTTP, and autoinstall are
provided by ordinary VMs.

The infrastructure images are configured at first boot rather than baking the
lab network into their disks. `vm.yaml` supplies each role's CIDR through the
VM's `env` map; the runtime NoCloud seed writes `/etc/vm/environment`, and each
image's `/usr/local/libexec/vm-first-boot` hook renders and applies its readable
netplan template. The DHCP hook also renders and validates dnsmasq configuration
before readiness succeeds.

The reusable infrastructure layers are based on the official Ubuntu 26.04
Resolute amd64 cloud image. Their Packer recipes declare
`local.vm_from = "library/ubuntu-26.04-amd64:latest"`; stack builds do not recursively
build or pull that parent, which is why `run.sh` builds it first. The PXE server
verifies and stores the official Ubuntu 26.04
live-server ISO, then serves its kernel, initrd, ISO, and NoCloud autoinstall
data. The workload image is only a blank 12 GiB qcow2 and requests network boot
once. Autoinstall selects `ubuntu-server-minimal`, installs the managed SSH key
and guest vsock bridge, reboots to disk, and becomes visible to `--wait-ready`.

On Debian or Ubuntu, `just install-host` installs the host packages and `vm`.
Prerequisites are reported by `vm doctor`. Bridges, TAPs, QEMU, and egress
processes remain unprivileged inside a per-user network namespace.

```sh
./examples/simple-pxe/run.sh
vm shell workload
```

Ubuntu cloud-image builds resolve the digest from Canonical's `SHA256SUMS`
manifest beside the selected release image. The live-server ISO used as a PXE
payload remains pinned to the reviewed release digest recorded in
`SOURCES.md`.

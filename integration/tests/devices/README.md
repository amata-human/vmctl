<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Core device acceptance

This case uses [`devices/simple`](../../../devices/simple) and test-only
fixtures wrapping a copy of the same doorbell model. The fixtures in
[`testdata`](testdata) form one Go module, because devices do not import one
another; `membership` and `regions` are its two device main packages. It checks:

- Per-port PCI vendor/device/class/revision enumeration, BAR sizes and independent register access through all six BARs.
- Guest BAR access, bidirectional broadcast interrupts, read-to-acknowledge and subsequent interrupts.
- Automatic local pairing and explicit TCP/TLS pairing between independent catalogs on the same host.
- One logical device attached to a host once and a DPU twice; every endpoint broadcasts to both peers and observes real PCI interrupts.
- Continued delivery between the two DPU attachments while the host VM is stopped, followed by host reconnection.
- Two devices in one VM, each paired with a separate peer VM, with no notification or interrupt on the idle pair.
- Continued delivery on one pair while the other peer VM is stopped, followed by reconnection.
- Explicit guest PCI placement at `0000:20:05.0`, automatic placement at
  `0000:01:00.0`, and stable addresses across stop/start.
- Stop/start with stable device identities and renewed interrupt delivery.
- Removal of private launch configuration after each device realizes.
- Guest-memory DMA on the host and DPU clients, with bus-master permissions, fault handling and a non-DMA server attachment.
- Read-only PCI VPD through Linux sysfs on two attachments, alongside PCIe,
  MSI-X and vendor capabilities, including partial reads, checksum, ignored
  writes and stable identity across stop/start.
- Stack cleanup, including partially completed setup or validation.

`check.c` is a test-only guest probe. Linux's existing `uio_pci_generic` driver
reports actual INTx delivery through `/dev/uio*`; the probe acknowledges the
device through its doorbell BAR and unmasks INTx through PCI configuration space. See the
[kernel UIO documentation](https://www.kernel.org/doc/html/latest/driver-api/uio-howto.html#generic-pci-uio-driver).
The guest setup installs the matching kernel modules package if UIO is missing.
The DMA phase builds `dma-check.c` as a test-only kernel module inside each
disposable guest, installing matching kernel headers and build tools. It
allocates coherent buffers through Linux's DMA API and tests copies from 1 byte
through 1 MiB, unaligned lengths, destination bounds, bus-master disable/enable,
invalid addresses, overflow, oversized requests and MMIO rejection. Faults must
leave the valid destination unchanged and allow a subsequent valid copy. The
module is unloaded on success and failure. There is no guest network client or
runtime library.

Run on a prepared x86_64 or aarch64 KVM test host with Go, a C compiler
with static libc, and the usual acceptance root digest/registry settings:

```sh
sudo vm host setup --apply --native-devices
just test-acceptance devices
```

CI installs and reapplies this managed runtime through host setup before running
the device case. Native-device VMs discover it without a daemon PATH override.

For an isolated local run without registry credentials, set
`VM_INTEGRATION_DEVICE_ROOT_ARCHIVE` to an absolute image archive previously
created by `vm image export library/ubuntu-26.04-amd64:latest --output FILE`.
CI always pulls its digest-pinned root. `VM_INTEGRATION_DEVICE_PORT` overrides
the TCP test's loopback port (default 27444).

On ARM, export `library/ubuntu-26.04-arm64:latest` and provide that archive with
`VM_INTEGRATION_DEVICE_ROOT_ARCHIVE`. The case selects the ARM stack fixtures and
compiles the same guest probe for the host architecture. The ARM fixtures use
`/usr/share/qemu-efi-aarch64/QEMU_EFI.fd`, as in the ARM root-image boot test;
install the distribution's `qemu-efi-aarch64` package on the test host.
Both architectures run
the same enumeration, interrupt, pairing, restart and cleanup checks. The current
CI matrix runs this case on x86_64; ARM requires a prepared ARM KVM test host.

Guest preparation disables scheduled APT timers and waits for any active APT
job to finish. This prevents unattended upgrades from inhibiting the guest
poweroff requests used by the restart and disconnect checks.

The multiple-device phase uses three 1-vCPU, 1024-MiB VMs concurrently. The
single-device local and TCP phases run separately and continue to check existing
stack behavior. AMD64 and ARM fixtures cover the same topology. The three-port
phase runs two
1-vCPU, 1024-MiB VMs after the independent-pairs phase. Its test-only fixture
uses ABI 2 and declares `host`, `dpu`, and `server` ports with different
vendor/device/class/revision tuples and one, two, and six BARs respectively.
The probe checks each BAR's size and independent registers at offset 0x20 and
the last eight bytes. Doorbells use BAR0, BAR1, and BAR5 respectively, so the
interrupt rounds exercise indexed callbacks beyond BAR0. The probe observes
connected-peer count before sending a broadcast, and uses separate readiness
markers for the two receivers in the DPU guest.

After the membership checks, `dma.sh` runs against the same two VMs. The host
and DPU client ports declare DMA; the server port omits it. All three attachments
must pass before teardown. This tests the normal PCI DMA address space without
a guest IOMMU; it does not prove IOMMU isolation.

This case does not prove physical cross-host routing or maximum-capacity PCI
enumeration. The simple model unit tests cover broadcasts to several peers; core
transport tests cover three authenticated participants.

The setup-generated `regions.yaml` fixture separates send and receive registers into two BARs and repeats bidirectional interrupts after restart.

The VPD phase uses the SDK's generic `pci-vpd` fixture. It has two attachments
in a single 1-vCPU, 1024-MiB guest and needs no custom guest driver. After the
normal image and SSH setup, it can also run independently:

```sh
bash integration/tests/devices/vpd.sh
```

Set `VM_INTEGRATION_STATE_DIR` to the prepared acceptance directory and use
`vm` from PATH. The script owns its VPD stack and removes it on success or
failure. It selects the AMD64 or ARM64 stack for the prepared host, reads
`SN`, `PN`, and checksum records from the kernel's `vpd` file, checks raw PCI
write completion without changing the read-only data, then repeats after a
VM stop/start. The fixture identity is fixed test data; persistence and shared
identity policy belong to individual device models.

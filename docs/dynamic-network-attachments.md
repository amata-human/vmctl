<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Dynamic network attachments

Use `vm network connect` to attach a managed Ethernet network to a standalone
VM. Use `vm network disconnect` to bring its link down, then reconnect to
bring the same interface back up. The `attach` and `detach` spellings are
also supported.

```sh
vm network connect lab node
vm network connect --ip 10.80.0.12/24 --mac 02:00:00:80:00:12 dataplane node
vm network disconnect dataplane node
vm network connect dataplane node
```

`ip` remains guest-address intent metadata. Attaching a NIC does not configure
the interface in the guest. A successful live attach means QEMU accepted the
TAP backend and guest-visible PCI device; the guest OS still owns discovery,
naming, and configuration.

## Capacity and slots

There is no configured NIC-count maximum. The retired `max_nic_slots` YAML
field and `--max-nic-slots` option have been removed. Capacity is determined by
available PCI endpoint positions in the saved machine topology.

Managed NICs have stable identities and logical slots independent of list
order. The shared hardware planner assigns their guest PCI positions alongside
volumes, native devices, and controllers. Removing a NIC leaves the others in
place; adding one uses the first free position. The daemon saves the full PCI
map and supporting buses before launch and preserves them across restarts.

Live managed NIC attachment is supported on x86_64 Q35 with the default
`virtio-net-pci` model. Startup prepares the available PCIe root ports so a
later attach can use a free port without moving another device. A legacy
runtime must be stopped and started once to acquire the new topology. Its
first launch with the new planner can change legacy PCI positions; subsequent
launches use the saved map. ARM64 retains stopped-machine attachment support.

Stopped-machine attach and detach change saved intent only. A subsequent start
realizes all desired attachments in their stable slots. A running attach
prepares one managed TAP, saves a `prepared` runtime phase, passes the TAP
descriptor to QEMU through QMP, adds the netdev and device, and then saves the
`attached` phase. An interrupted or ambiguous QMP result preserves `prepared`
state. Reconcile it without restarting when the observable effects are safe:

```sh
vm network reconcile --machine node
```

The machine-scoped command is idempotent and does not change desired NIC
intent. Omitting `--machine` retains the existing network-export reconciliation
behavior.

For each saved managed NIC, reconciliation verifies the current runtime boot
identity, finds the exact PCI frontend through structured `query-pci`, reads
its `netdev` property through QMP, and checks that the saved TAP exists in the
owned network namespace. A `prepared` NIC converges as follows:

- device, expected netdev, and TAP all present: save `attached`;
- device absent: idempotently remove any netdev-only remnant, prepare or reopen
  the TAP, retry the QMP attach, then save `attached`;
- device present with a different netdev, missing TAP, foreign namespace, or
  another contradictory observation: make no guessed mutation and require a
  stop/start.

An `attached` NIC whose QEMU or TAP effects no longer match saved state also
requires stop/start. An unreferenced `prepared` record is removed live only
when QEMU proves that its frontend device is absent; cleanup removes its
netdev-only effect, TAP, and saved runtime record in retry-safe order. Every
state update rechecks the boot ID and exact runtime-NIC snapshot, so a replaced
runtime cannot receive an attachment prepared for an earlier boot.

Other architectures, machine types, and NIC models can still attach a network
while stopped, but do not claim live-attach support.

## Disconnect and reconnect a NIC

Use `vm network detach <network> <machine>` to bring the guest NIC's link
down. The VM keeps running with the same PCI device, MAC address, and TAP.
The saved link state also applies on the next boot. Use
`vm network attach <network> <machine>` to bring that link up again with its
original settings. The legacy `detach --force` spelling has the same effect.

Inspect the NIC's `link_down` field with `vm inspect <machine>`. If the
runtime update was interrupted, the saved runtime phase is `link-pending`.
Repeat the network command to finish the update. On supported runtimes,
`vm network reconcile --machine <machine>` also reapplies a pending change.

Frozen machines must be unfrozen first. Imperative attach and detach reject
stack-managed machines; edit and redeploy the stack instead. `vm stack up`
owns stack NIC membership reconciliation.

## Stack reconciliation

For an existing stack machine, `vm stack up` preserves retained NIC identities
and slots. Entries may be reordered and additions may occur anywhere in YAML.
New NICs use the lowest free logical slot and PCI position. Retained entries
must keep their network, MAC and IP metadata; changing those values requires
stack teardown and recreation.

A new NIC is attached live when the running runtime supports it. A
stopped machine receives the complete desired NIC set before normal startup.
Removing any NIC, reconciling a prepared attachment, or adding to a runtime
without live-attach support recycles the guest exactly once with the complete
new desired set.

Interactive `stack up` confirms all required guest restarts once before network
or machine mutation. Non-interactive use must pass `--force`; that option skips
confirmation and force-stops each affected guest before restarting it. A
gracefully confirmed operation uses normal guest shutdown. Successful changes
to earlier machines remain visible if a later machine fails, and a repeated
`stack up` continues from saved intent.

## Live acceptance

The maintained L0 case `dynamic-network-attachments` runs directly on an
amd64 acceptance host with KVM when available and TCG otherwise. It uses the
repository-built `vm` CLI to boot an x86_64/Q35 node and peer, attach the
node's second NIC live, discover it in the guest by its requested MAC,
configure addresses, and verify bidirectional Ethernet traffic. It reconciles
the attached NIC twice, removes it by redeploying the stack manifest,
proves the guest NIC and old TAP are absent, and repeats the attach path before
final cleanup. A standalone guest then disconnects and reconnects its network
without changing its boot ID. The test checks guest carrier and connectivity.
Deterministic protocol and lifecycle tests inject the partial
QMP, TAP, and saved-state boundaries that the live case cannot safely force.

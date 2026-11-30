<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Managed network links

`vm network link` connects one managed flat-L2 network to one existing Ethernet
interface in the current network namespace. It is the managed alternative to
exporting a network and then maintaining a Linux bridge with separate `ip link`
commands.

The intended container workflow is:

```sh
vm network create --mtu 1500 bmc-admin
sudo vm network link create --interface admin-uplink bmc-admin
vm network link inspect bmc-admin
```

The target may be a physical Ethernet device or a veth supplied by Multus,
bridge CNI, or another container runtime. `vm` creates a stable network export
and an internal Linux bridge, attaches the export and target to that bridge,
and saves enough intent to recreate the VM-owned objects after runtime loss.
The selected target remains externally owned.

To forward LLDP advertisements between guests and the linked interface, enable
the network option at creation:

```sh
vm network create --option forward-lldp=true fabric
sudo vm network link create --interface fabric-uplink fabric
vm network inspect fabric
```

`--option` accepts repeatable `KEY=VALUE` arguments. The supported option is
`forward-lldp=true|false`, defaulting to `false`; unknown keys, duplicate keys,
and values other than `true` or `false` are rejected. The setting persists with
the network and applies to its guest bridge and the managed host-link bridge,
including when either bridge is recreated. It also works on networks used only
between guests, without a managed link. Inspection reports `FORWARD LLDP` in
text output and `options.forward-lldp` in JSON.

LLDP forwarding covers destination `01:80:c2:00:00:0e`. It does not enable LACP
or change IP link-local configuration. Existing networks keep LLDP forwarding
disabled; recreate a network to change its options. Any additional bridges
outside Vmctl must also permit LLDP for advertisements to cross them.

Stacks expose the same option under each owned network:

```yaml
networks:
  fabric:
    options:
      forward-lldp: true
    link:
      interface: fabric-uplink
```

The options mapping works in stack formats 0.1–0.6; the `link` mapping requires
format 0.3 or later. Changing `forward-lldp` requires `stack down` and recreation.
External network references cannot declare options.

## Commands

```text
vm network link create --interface <interface> [--format text|json] <network>
vm network link list
vm network link inspect [--format text|json] <link|network>
vm network link reconcile <link|network>
vm network link remove <link|network>
```

Link targets resolve by exact link ID, managed-network ID, or managed-network
name. A repeated create for the same saved network and interface reconciles the
existing identity. Requesting a different interface for a linked network, or
an interface already used by another link, fails without rewiring either L2
domain.

Create refuses to adopt a pre-existing `vm network export`. Hide that export
first if the managed link should own the network's external connection:

```sh
sudo vm network unexport bmc-admin
sudo vm network link create --interface admin-uplink bmc-admin
```

Create, reconcile, and remove require `CAP_NET_ADMIN`. When the invoking
process lacks it, the diagnostic prints an exact privileged retry command that
retains the selected state directory.

## Target-interface contract

Before mutation, `vm` requires the target to:

- exist in the network namespace where the command runs;
- be an Ethernet endpoint rather than a loopback, Linux bridge, or bond;
- be up and use exactly the managed network's MTU;
- have no IPv4 address, global IPv6 address, or non-link-local route; and
- have no current master, except the exact saved VM-owned bridge during
  reconciliation.

An IPv6 link-local address and its link-local route are tolerated because the
kernel or container networking may create them automatically. `vm` does not
remove them. All other L3 configuration is a conflict: the command never
deletes addresses, routes, or a foreign master to make the target acceptable.

For Multus transit ports, configure empty IPAM and disable source-MAC filtering.
One linked port intentionally carries frames from all guest MAC addresses on
the managed network.

## Ownership and removal

Each link has a stable ID and a generated bridge name derived from that ID.
The bridge carries the ownership alias `vm-network-link:<id>`. The associated
export retains its own stable identity and ownership alias. Reconciliation and
removal mutate or delete an existing bridge only when the alias proves that it
belongs to the saved link.

A linked bridge contains exactly two host-side members:

```text
guest TAPs -- managed bridge -- export veth -- link bridge -- external interface
```

An unexpected third member is an ownership conflict, not something `vm`
silently detaches. `vm network link remove` detaches the selected external
interface, deletes the VM-owned bridge and export, and removes saved link
intent. It never deletes, renames, addresses, moves, or changes the MTU of the
external interface.

## Recovery

The saved states distinguish desired presence or absence from an operation
that is still applying. `vm network link inspect` reports the observed runtime
as `ready`, `absent`, `target-missing`, `partial`, or `conflict`.

After a pod or network-namespace replacement, wait for CNI to recreate the
external interface with the same name, then run:

```sh
sudo vm network link reconcile bmc-admin
```

Reconcile recreates only the saved export, owned bridge, and expected
memberships. If the target name now identifies an incompatible, numbered, or
otherwise occupied interface, reconciliation reports a conflict and leaves it
unchanged. Reconcile also finishes an interrupted removal whose saved desired
state is `absent`.

One network may have only one managed link, and one external interface may be
used by only one managed link. Format 0.3 stack YAML composes this same resource
through `networks.<name>.link.interface`. Stack-owned links carry the stack
owner, cannot be removed through the imperative command, converge before any
stack VM starts, and are removed before their owned networks during
`vm stack down`.

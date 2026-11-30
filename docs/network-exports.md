<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Host network exports

`vm publish <network>` creates a host interface on a managed Ethernet segment.
With shell completion enabled, type `vm publish` followed by a space and press
Tab to see managed network names alongside the `list` and `ls` subcommands.
If you installed a generated completion script, regenerate it with
`vm completion bash`, `vm completion zsh`, or `vm completion fish` and reload
it in your shell.
Use `vm unpublish <network>` to withdraw the interface. Existing VMs keep
running through both operations. The equivalent grouped commands are
`vm network export` and `vm network unexport`.

Publishing and withdrawing host interfaces requires `CAP_NET_ADMIN` in the
host network namespace. `vm` attempts the operation as invoked and never runs
`sudo` itself. If the host rejects publication, retry explicitly:

```sh
sudo vm network export default
```

Use the same project directory, `.vm.cfg`, or explicit `--state-dir` as the
unprivileged stack commands. When invoked by `sudo`, `vm` restores SQLite and
lock-file ownership to the invoking user. Without an override or project
configuration, a sudo invocation resolves the invoking user's default state
directory rather than root's.

Each network has at most one export. SQLite retains its UUID, host and VM-side
interface names, locally administered MAC, MTU, and desired state. Kernel
links are observed runtime and may disappear independently, particularly on
reboot. A visible export retains only its network's isolated namespace, even
when no VM is running.

```sh
vm publish default
vm network inspect default
vm network list
vm network reconcile
vm unpublish default
```

Export and repeated unexport of a previously exported network are idempotent.
Unexport of a never-exported network reports that no export exists.
Unexporting removes the veth without
disrupting VM-to-VM traffic and retains its identity; exporting again restores
the same name, MAC, and MTU. It refuses to withdraw a peer that appears to have
been moved into a live consumer namespace.

Exporting an otherwise empty network starts its namespace anchor and realizes
only that network's bridge. Unexporting stops the anchor when no machine or
pair still consumes the network.

Destroying an exported network is refused until it is unexported. The error
includes the exact privileged `sudo vm --state-dir ... network unexport ...`
command to run before retrying network or stack destruction.

If a stack uses an export whose desired state is `visible` but whose runtime
is absent, `vm stack up` still succeeds and prints one warning per affected
network:

```text
warning: network "default" was exported but its host veth is absent; run `vm network export default` to repair it
```

Repair is always explicit. Stack startup and unprivileged reconciliation do
not elevate privileges or silently recreate host interfaces.

## Multus

The exported veth is a normal host interface; `vm` has no Kubernetes or CNI
dependency. For one node-local pod, use the stock `host-device` CNI plugin and
select the stable host interface name printed by:

```sh
sudo vm network export --format json default
```

The plugin moves the host peer into the pod and returns it on CNI deletion.
While moved, `vm network inspect default` reports the runtime as `attached`.
One direct export serves one pod at a time.

When CNI has already created an unnumbered transit interface inside the VM
runtime's network namespace, use `vm network link create` instead of scripting
a second bridge around an imperative export. The managed-link workflow owns
its export and bridge as one recoverable resource; see
[managed network links](network-links.md).

For multiple pods, attach the exported peer to a host Linux bridge or OVS and
use the corresponding stock CNI plugin for pod fanout. That bridge and pod
lifecycle remain operator-owned. Avoid connecting the export back into its
own L2 path, which would create a loop.

An exported peer has full Ethernet access and can observe or spoof ARP, DHCP,
router advertisements, DNS, and PXE traffic. Kubernetes NetworkPolicy may not
govern a secondary interface.

<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Publish networks and machine ports

`vm publish <network>` connects the selected managed L2 network to the host
using the same persistent host interface as `vm network export`. Use
`vm network inspect <network>` to see the interface and export status.
`vm unpublish <network>` removes the host connection. For a numeric network
name, use `vm network unexport <network>` to distinguish it from a host port.

Port mappings forward individual TCP or UDP services through the VM's egress NIC.

## Contract

The target machine must be running with `allow_egress` enabled, and the guest
service must listen on the egress NIC or a wildcard guest address. Publishing
does not discover a guest address and never reads `MachineNIC.IP`.

Specify the host port, machine name, and guest port. The bind address defaults
to `127.0.0.1` and the protocol defaults to TCP. Supply a numeric host IP to
choose another interface or append `/udp` to forward datagrams.

```sh
vm publish 8888:web:80
curl http://127.0.0.1:8888/
```

```sh
vm publish 0.0.0.0:8053:dns:53/udp
vm publish '[::1]:8443:web:443/tcp'
vm run --allow-egress -p 127.0.0.1:8080:80 web-image
```

With `vm run -p` or `--publish`, omit the machine name because the mapping
belongs to the new VM. Bracket IPv6 addresses. Bind to `0.0.0.0` to accept
traffic on all host IPv4 interfaces, or `[::]` for all IPv6 interfaces.

The per-user Vmctl daemon handles publication requests. Managed passt owns the
host listener and forwards traffic through QEMU's `egress` UNIX-stream network
backend. Live changes update the managed egress process; legacy runtimes retain
the QMP `hostfwd_add`/`hostfwd_remove` fallback for IPv4. IPv6 binds require managed passt egress. No privileged host networking
changes are needed. Host ports below the system's unprivileged-port threshold
may fail because the listener remains unprivileged.

## Persistence and inspection

Publications are machine-owned SQLite records. They configure managed passt
whenever the machine starts, so stopping a machine removes the listener while
retaining its desired publication for restart.

```sh
vm publish list
vm publish list web
vm publish ls --format json web
vm inspect web
vm unpublish 8888/tcp
vm unpublish 0.0.0.0:8053/udp
vm unpublish '[::1]:8443/tcp'
```

The listen address, host port, target machine, guest port, and protocol are
shown by `publish list`. Add `--format json` for an array of listener records
with machine names and IDs.
Host address, port and protocol identify each listener. A wildcard bind reserves
that port on every address in its IP family for the chosen protocol.

Normal `vm rm` refuses a machine with publications. `vm rm -f`
removes live forwarding rules and their stored intent before terminating and
destroying the machine. Stack teardown removes its machine publications as
part of deleting the stack.

## Stack YAML

Stack port mappings use TCP on host loopback.

```yaml
vms:
  web:
    image: example/web
    allow_egress: true
    publish:
      - host_port: 8888
        guest_port: 80
        protocol: tcp
```

Stack validation rejects publications without `allow_egress: true`, invalid
ports or protocols, and duplicate host listeners. See
`examples/port-publish` for a complete Ubuntu/nginx build and host-side curl
assertion.

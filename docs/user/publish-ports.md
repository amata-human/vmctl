<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Publish a port

Port publishing forwards TCP or UDP traffic from a host address to a VM.
The default bind is `127.0.0.1` over TCP. The machine must be running with `allow_egress: true`, and its
service must listen on a wildcard address or its egress interface.

## Publish an additional host port

Start [Your first VM](first-vm.md) and leave it running. Its nginx service
already listens on guest port 80. Add a second host listener on port 8889:

```sh
vm publish 8889:publish-nginx:80
vm publish list publish-nginx
curl --fail http://127.0.0.1:8889/
```

The argument order is **host port : machine name : guest port**. You should see
the same `vm port publishing reached nginx` page as on port 8888.

This example listens on host loopback. To serve UDP on a specific interface,
supply its address and append `/udp`, as in `vm publish 192.0.2.10:8053:dns:53/udp`.
To connect the host directly to a managed network, use `vm publish <network>`.

## Remove the added listener

```sh
vm unpublish 8889/tcp
```

The original stack-managed listener on port 8888 remains. When finished with
the entire tutorial:

```sh
vm stack down -f examples/port-publish/vm.yaml
```

A publication is remembered across machine stops and starts. Removing the
stack removes its machine-owned publications.

For services that should be published every time a stack is created, declare
`publish` in the stack file. The complete syntax is in the
[port publishing reference](../port-publishing.md).

<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Your first VM

Run one Ubuntu VM serving an nginx web page, reachable on port 8888 of your
host. This example publishes its web service on host TCP port 8888.

Run the following commands from the Vmctl repository root. The maintained
[port-publishing example](../../examples/port-publish/README.md) owns the stack
and its build recipe; there is no YAML to copy into another directory.

## Validate and build

```sh
vm stack validate -f examples/port-publish/vm.yaml
vm stack build -f examples/port-publish/vm.yaml
```

Validation checks the manifest before resources are created. The first build
downloads Ubuntu and installs nginx; later builds reuse matching cached inputs.

## Start and inspect

```sh
vm stack up -f examples/port-publish/vm.yaml
vm stack ps -f examples/port-publish/vm.yaml
vm publish list publish-nginx
```

The stack creates `publish-nginx` and publishes guest TCP port 80 on host
loopback port 8888. Wait for startup to finish, then open
<http://127.0.0.1:8888/> or run:

```sh
curl --fail http://127.0.0.1:8888/
```

The response should contain `vm port publishing reached nginx`.

## Open a shell

```sh
vm shell publish-nginx
```

Use `exit` to return to the host. You can also run a single command:

```sh
vm shell publish-nginx -- uname -a
```

## Clean up

```sh
vm stack down -f examples/port-publish/vm.yaml
```

This removes the stack's machine and publication. Built images remain available
for reuse. To pause the machine while retaining its writable disk, use
[stack stop](manage-stacks.md) instead.

Next, build [your first multi-machine lab](../../GETTING_STARTED.md), or learn
how to [publish another port](publish-ports.md).

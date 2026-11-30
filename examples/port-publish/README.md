<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Port publishing

This focused single-machine lab builds one Ubuntu VM with nginx installed by
cloud-init and publishes guest TCP port 80 as `127.0.0.1:8888` on the host. The
VM uses the ordinary default flat L2 network; publishing is provided by its
separate managed passt egress NIC and does not assign or discover an address on that L2
network.

With the installed `vm` client matching the configured daemon, run from the
repository root:

```sh
vm stack build -f examples/port-publish/vm.yaml
vm stack up -f examples/port-publish/vm.yaml
VM_BIN=vm examples/port-publish/verify.sh
```

The verification script curls the loopback listener and requires the exact
custom page body, `vm port publishing reached nginx`.

To inspect or remove the publication:

```sh
vm publish list publish-nginx
vm unpublish 8888/tcp
```

To remove the example stack, including its persistent publication:

```sh
vm stack down -f examples/port-publish/vm.yaml
```

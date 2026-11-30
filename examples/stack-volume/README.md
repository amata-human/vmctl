<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Persistent stack volume

This focused format 0.4 example exposes a 4 GiB sparse raw block volume to one
Ubuntu guest. The guest sees an unformatted additional virtio block device;
partitioning, formatting, and mounting are deliberately left to guest policy.

```sh
vm stack validate -f examples/stack-volume/vm.yaml
vm stack up --build -f examples/stack-volume/vm.yaml
vm volume ls
vm volume inspect stack-volume/data
vm stack down -f examples/stack-volume/vm.yaml
```

Ordinary teardown deletes the machine but retains `stack-volume/data`. A later
`stack up` reattaches that same block image to the replacement machine. When
the data is no longer needed, delete it explicitly:

```sh
vm stack down --volumes -f examples/stack-volume/vm.yaml
```

The path printed by `vm volume ls` is suitable for operator-managed loop-device
inspection only while the volume is detached. `vm` does not mount or unmount
the filesystem.

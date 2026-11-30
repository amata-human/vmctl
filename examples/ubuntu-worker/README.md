<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Ubuntu worker image

This example builds `ubuntu/worker`, a minimal reusable lab workload image with
a `vm` user, two CPUs, 2 GiB of memory, and SSH access over the host-to-guest
vsock transport.

Build the repository commands and image in the default user state directory:

```sh
just build
vm build \
  -t ubuntu/worker examples/ubuntu-worker
```

Run a worker on an existing network:

```sh
vm run \
  --name ubuntu-worker --network default ubuntu/worker
```

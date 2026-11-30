<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Network-service images

This image-only stack groups four reusable lab-service build directories:
`dhcp-server`, `pxe-server`, `endpoint`, and `dpu`. Build all four into the
ordinary versioned image catalog in the default user state directory:

```sh
just build
vm stack build \
  -f examples/network-services/vm.yaml
```

This is a standalone image catalog. Consuming stacks must reference the image
tags explicitly and arrange their own builds. The current NICo lab uses its
own library image chain rather than this stack.

Image metadata supplies architecture, CPU, memory, SSH, and probe defaults.
Network attachments and guest environment values remain explicit in each
consuming host-local stack. In a cross-host lab, each host needs the images it
runs; pairing a network does not merge or populate the local image catalogs.

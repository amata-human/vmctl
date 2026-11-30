<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# InfiniBand device

The InfiniBand implementation and documentation are maintained in
[vmctl-library](https://github.com/NVIDIA-dev/vmctl-library):

- [Implementation and acceptance contract](https://github.com/NVIDIA-dev/vmctl-library/blob/main/devices/infiniband/README.md)
- [User guide](https://github.com/NVIDIA-dev/vmctl-library/blob/main/docs/user/infiniband.md)
- [Device implementation](https://github.com/NVIDIA-dev/vmctl-library/tree/main/devices/mlx5/cmd/mlx5-ib)

The guest images, two-HCA lab, and executable acceptance tests belong to
[vmctl-examples/examples/infiniband](https://github.com/NVIDIA-dev/vmctl-examples/tree/main/examples/infiniband).

These components are under development on the `ggallagher/infiniband` branches;
the links above describe their intended locations after review and merge.
vmctl core supplies the native PCI, DMA, interrupt, storage, and authenticated
peer SDK used by the device.

<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Extend Ubuntu with MicroK8s

This lab adds a MicroK8s image layer on top of Vmctl's reusable Ubuntu library
image, then runs it as a single-node VM with an nginx workload. Choose it to
see how to add your own software to a library image and carry that layer into a
working service.

## Before you start

Use a Linux host with Vmctl and KVM configured, at least 4 GiB available for
the VM, and internet access. The matching published Ubuntu library image for
the host must already be available in Vmctl's local image catalog. The lab
builds the MicroK8s layer; it does not build Ubuntu from scratch.

From the Vmctl repository root, start the lab:

```sh
./examples/microk8s/run.sh
```

Open <http://127.0.0.1:8889/> to see the nginx welcome page. You can inspect
the cluster with:

```sh
vm shell microk8s -- sudo microk8s kubectl get nodes
vm shell microk8s -- sudo microk8s kubectl get pods,services
```

When finished, remove the VM and its published port:

```sh
./examples/microk8s/down.sh
```

See the [MicroK8s lab README](../../../examples/microk8s/README.md) for the
image requirements, deployment details, and single-node lab limitations.

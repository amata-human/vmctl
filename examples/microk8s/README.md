<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Extend a lab with MicroK8s

This example extends vmctl's reusable Ubuntu 26.04 library image with a
MicroK8s layer, then runs it as a single-node host. It deploys an nginx workload
and makes its HTTP service available on the host at `127.0.0.1:8889`. The
guest's Kubernetes `NodePort` listens on port `30080`; the stack publishes that
port through vmctl.

The image installs MicroK8s 1.35 from Canonical's stable snap channel. Each
build waits for MicroK8s to become ready, then resets its generated cluster
state so the running VM initializes with its own network identity. See the
[MicroK8s installation guide](https://microk8s.io/docs/getting-started) for the
installation method and [cluster guide](https://microk8s.io/docs/clustering) if
you want to extend this single-node lab to multiple VMs.

The example runs natively on x86_64 and AArch64 Linux hosts with vmctl and KVM
set up. It needs internet access for the MicroK8s image build and workload
image pull, and at least 4 GiB of memory available to the guest. The matching
published Ubuntu 26.04 library image must already be available in vmctl's local
image catalog: `library/ubuntu-26.04-amd64:latest` on x86_64 or
`library/ubuntu-26.04-arm64:latest` on AArch64. The startup script builds only
the MicroK8s layer on top of that base; it does not build Ubuntu. MicroK8s and
its workload are slow under software emulation.

From the core repository root, start the lab and verify the web service. The
script selects the matching x86_64 or AArch64 stack and image recipe from the
host architecture:

```sh
./examples/microk8s/run.sh
```

To use the stack directly, select `examples/microk8s/vm-amd64.yaml` on an
x86_64 host or `examples/microk8s/vm-arm64.yaml` on an AArch64 host.

Open <http://127.0.0.1:8889/> to see the nginx welcome page. The stack's
`publish` entry binds the host port to loopback, while the guest's NodePort
service remains on its private VM network.

Inspect the cluster from the host:

```sh
vm shell microk8s -- sudo microk8s kubectl get nodes
vm shell microk8s -- sudo microk8s kubectl get pods,services
```

When finished, remove the VM and its published port:

```sh
./examples/microk8s/down.sh
```

The example is a single-node learning lab. It does not model a multi-node or
high-availability Kubernetes deployment.

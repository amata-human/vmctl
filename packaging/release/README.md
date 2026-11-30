<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# vm

Build and run local VM labs from YAML.

Use the archive matching your Linux host architecture (`amd64` or `arm64`).
Automatic installation supports Debian and Ubuntu on both architectures.
The supported core runtime tier is amd64 with a systemd user manager; arm64
runtime qualification remains best effort. Other Linux distributions require
manual dependency setup. See the [host support policy](https://github.com/NVIDIA-dev/vmctl/blob/main/docs/compatibility.md#host-support).

From the extracted archive directory, install the included binary and prepare
your host. Run the user-service commands without `sudo`:

```sh
sudo install -m 0755 ./vm /usr/local/bin/vm
export PATH="/usr/local/bin:$PATH"
vm version
sudo vm host setup --apply --build-tools
vm setup
vm doctor
```

VMs using host-provided egress require QEMU 8.0 or newer. The runtime requires
vhost-vsock; image builds in the reusable library require working KVM.
See [host setup](https://github.com/NVIDIA-dev/vmctl/blob/main/docs/host-setup.md)
for prerequisites and administrator-managed installation.

Follow [Getting Started](https://github.com/NVIDIA-dev/vmctl/blob/main/GETTING_STARTED.md)
for a complete lab, or browse the [examples](https://github.com/NVIDIA-dev/vmctl/tree/main/examples).
Examples and their build inputs are in the source repository, not this archive.
Use the source revision reported by `vm version` when selecting matching examples
and documentation.

Licensed under [MIT](https://github.com/NVIDIA-dev/vmctl/blob/main/LICENSE);
a copy is included as `LICENSE`. Report vulnerabilities through the
[security policy](https://github.com/NVIDIA-dev/vmctl/blob/main/SECURITY.md).

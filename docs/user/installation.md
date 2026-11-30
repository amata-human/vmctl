<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Installation and host setup

Prepare a Linux host and the per-user runtime before starting a VM. See the
[host setup reference](../host-setup.md) for arm64 and other host details.

## Install the command

If `vm` is already installed, proceed to host setup. To build from source,
install Git and Go 1.26 or newer, then run:

```sh
git clone https://github.com/NVIDIA-dev/vmctl.git
cd vmctl
mkdir -p "$HOME/.local/bin"
go build -o "$HOME/.local/bin/vm" ./cmd/vm
sudo install -m 0755 "$HOME/.local/bin/vm" /usr/local/bin/vm
export PATH="/usr/local/bin:$PATH"
```

## Prepare the host

Install the runtime and image-build dependencies, then configure host access
for the invoking user. This requires sudo and can install packages and host
security rules:

```sh
sudo vm host setup --apply --build-tools
```

Run `vm host setup` without `--apply` to review the setup plan before making
changes.

## Start the user runtime

Run these commands as your normal user:

```sh
vm setup
vm doctor
```

`vm setup` registers and starts the per-user daemon. Resolve any required
checks reported by `vm doctor` before continuing. Some image builds may require
usable `/dev/kvm` when they use host CPU features or explicitly require
acceleration.

After upgrading the installed command, follow the
[host setup reference](../host-setup.md) and rerun `vm setup` so the client and
daemon use the intended installation.


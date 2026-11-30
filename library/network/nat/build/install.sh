#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu

export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y --no-install-recommends nftables python3
printf '%s\n' 'net.ipv4.ip_forward=1' >/etc/sysctl.d/90-vm-gateway.conf
systemctl enable nftables

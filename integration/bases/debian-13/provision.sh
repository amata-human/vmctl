#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

export DEBIAN_FRONTEND=noninteractive

cloud-init status --wait
apt-get update
apt-get install -y --no-install-recommends \
  ca-certificates \
  socat \
  sudo \
  systemd-resolved

printf '%s\n' 'network: {config: disabled}' \
  >/etc/cloud/cloud.cfg.d/99-disable-network-config.cfg
rm -f /etc/network/interfaces.d/50-cloud-init
install -d -m 0755 /etc/systemd/network
cat >/etc/systemd/network/20-vm-integration.network <<'EOF'
[Match]
Name=en* eth*

[Network]
DHCP=yes
IPv6AcceptRA=yes

[Link]
RequiredForOnline=no
EOF
ln -sf /run/systemd/resolve/stub-resolv.conf /etc/resolv.conf
systemctl enable systemd-networkd.service systemd-resolved.service

install -d -m 0755 /usr/local/libexec
install -m 0755 /tmp/vm-integration-first-boot \
  /usr/local/libexec/vm-first-boot
install -m 0644 /tmp/vm-vsock-ssh.service \
  /etc/systemd/system/vm-vsock-ssh.service
printf '%s\n' vhost_vsock \
  >/etc/modules-load.d/vm-integration.conf
systemctl enable vm-vsock-ssh.service
loginctl enable-linger vm

cloud-init clean --logs
rm -f /var/lib/dbus/machine-id
truncate -s 0 /etc/machine-id

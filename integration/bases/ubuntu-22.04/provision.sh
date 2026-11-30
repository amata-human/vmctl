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
  sudo

printf '%s\n' 'network: {config: disabled}' \
  >/etc/cloud/cloud.cfg.d/99-disable-network-config.cfg
rm -f /etc/netplan/50-cloud-init.yaml
printf '%s\n' \
  'network:' \
  '  version: 2' \
  '  ethernets:' \
  '    runtime:' \
  '      match:' \
  '        name: "e*"' \
  '      dhcp4: true' \
  '      optional: true' \
  >/etc/netplan/50-vm-integration.yaml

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

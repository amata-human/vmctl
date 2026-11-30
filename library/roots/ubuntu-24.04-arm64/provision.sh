#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

export DEBIAN_FRONTEND=noninteractive

cloud-init status --wait
apt-get update
apt-get install -y --no-install-recommends ca-certificates cloud-init openssh-server socat sudo

printf '%s\n' 'network: {config: disabled}' >/etc/cloud/cloud.cfg.d/99-disable-network-config.cfg
rm -f /etc/netplan/50-cloud-init.yaml
cat >/etc/netplan/50-vm-library.yaml <<'NETPLAN'
network:
  version: 2
  ethernets:
    runtime:
      match:
        name: "e*"
      dhcp4: true
      optional: true
NETPLAN

systemctl enable ssh
# Ubuntu 24.04 does not generate the vsock SSH socket supplied by Ubuntu 26.04.
install -m 0644 /tmp/vm-vsock-ssh.service /etc/systemd/system/vm-vsock-ssh.service
systemctl enable vm-vsock-ssh.service
install -d -m 0755 /usr/local/libexec
install -m 0755 /tmp/vm-library-first-boot \
  /usr/local/libexec/vm-library-authorize-key
install -m 0755 /tmp/vm-library-first-boot /usr/local/libexec/vm-first-boot

# Child builds and final VMs must see their own NoCloud instance identity.
cloud-init clean --logs
rm -f /var/lib/dbus/machine-id
truncate -s 0 /etc/machine-id

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

export DEBIAN_FRONTEND=noninteractive

cloud-init status --wait
apt-get update
apt-get install -y --no-install-recommends dnsmasq nftables
if [[ "$(uname -m)" == aarch64 ]]; then
  apt-get install -y --no-install-recommends grub-efi-arm64-signed
  install -m 0644 /usr/lib/grub/arm64-efi-signed/grubnetaa64.efi.signed /srv/tftp/grubnetaa64.efi
fi
printf '%s\n' 'net.ipv4.ip_forward=1' >/etc/sysctl.d/90-command-pxe-gateway.conf
install -d -m 0755 /usr/local/libexec/vm-library/command--pxe
install -m 0755 /tmp/command-pxe-configure \
  /usr/local/libexec/vm-library/command--pxe/configure
if ! grep -Fxq command--pxe /etc/vm-library/components; then
  printf '%s\n' command--pxe >>/etc/vm-library/components
fi
systemctl enable dnsmasq nftables
apt-get clean
cloud-init clean --logs
rm -f /var/lib/dbus/machine-id
truncate -s 0 /etc/machine-id

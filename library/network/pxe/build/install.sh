#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

export DEBIAN_FRONTEND=noninteractive
: "${UBUNTU_ISO_URL:?UBUNTU_ISO_URL is required}"
: "${UBUNTU_ISO_CHECKSUM:?UBUNTU_ISO_CHECKSUM is required}"

apt-get update
apt-get install -y --no-install-recommends curl nginx python3 tftpd-hpa
install -d -m 0755 /srv/http/autoinstall /srv/tftp /mnt/ubuntu-iso

curl --fail --location --show-error --silent --retry 3 "$UBUNTU_ISO_URL" --output /srv/http/ubuntu-26.04-live-server-amd64.iso
printf '%s  %s\n' "${UBUNTU_ISO_CHECKSUM#sha256:}" /srv/http/ubuntu-26.04-live-server-amd64.iso | sha256sum -c -
mount -o loop,ro /srv/http/ubuntu-26.04-live-server-amd64.iso /mnt/ubuntu-iso
cp /mnt/ubuntu-iso/casper/vmlinuz /mnt/ubuntu-iso/casper/initrd /srv/http/
umount /mnt/ubuntu-iso
cp /srv/http/vmlinuz /srv/http/initrd /srv/tftp/

printf '%s\n' \
  'TFTP_USERNAME="tftp"' \
  'TFTP_DIRECTORY="/srv/tftp"' \
  'TFTP_ADDRESS=":69"' \
  'TFTP_OPTIONS="--secure"' \
  >/etc/default/tftpd-hpa
printf '%s\n' 'server { listen 80 default_server; root /srv/http; location / { autoindex on; } }' >/etc/nginx/sites-available/default
systemctl enable nginx tftpd-hpa

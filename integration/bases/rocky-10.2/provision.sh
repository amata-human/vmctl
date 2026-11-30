#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

cloud-init status --wait
dnf install -y \
  acl \
  ca-certificates \
  curl \
  dnf-plugins-core \
  gcc \
  make \
  xz \
  edk2-ovmf \
  iproute \
  ipxe-roms-qemu \
  openssh-clients \
  qemu-img \
  qemu-kvm-core \
  socat \
  sudo \
  tar \
  util-linux \
  wireguard-tools \
  xorriso

dnf config-manager --add-repo \
  https://rpm.releases.hashicorp.com/RHEL/hashicorp.repo
dnf install -y packer

# --skip-deps requires vm's managed release, not the distro passt package.
passt_version=2026_01_20.386b5f5
passt_destination=/usr/local/lib/vm/passt/$passt_version
install -d -m 0755 "$passt_destination"
passt_work=$(mktemp -d)
trap 'rm -rf -- "$passt_work"' EXIT
(cd "$passt_work" && PASST_VERSION="$passt_version" bash /tmp/vm-install-passt)
install -m 0755 "$passt_work/passt" "$passt_destination/passt"
rm -rf -- "$passt_work"
trap - EXIT

ln -s /usr/libexec/qemu-kvm /usr/local/bin/qemu-system-x86_64
usermod --append --groups kvm vm

install -d -m 0755 /usr/local/libexec
install -m 0755 /tmp/vm-integration-first-boot \
  /usr/local/libexec/vm-first-boot
printf '%s\n' vhost_vsock \
  >/etc/modules-load.d/vm-integration.conf
loginctl enable-linger vm

cloud-init clean --logs
rm -f /var/lib/dbus/machine-id
truncate -s 0 /etc/machine-id

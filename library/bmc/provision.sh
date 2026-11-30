#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

export DEBIAN_FRONTEND=noninteractive

cloud-init status --wait
apt-get update
apt-get install -y --no-install-recommends curl podman patch ca-certificates

bash /tmp/bmc-source/build-guest.sh

install -d -m 0755 /etc/containers/registries.conf.d /usr/local/libexec
install -m 0755 /tmp/vm-bmc-virsh /usr/local/libexec/vm-bmc-virsh
install -m 0755 /tmp/bmc-source/run-bmc-mock.sh /usr/local/libexec/vm-run-bmc-mock
install -m 0644 /tmp/bmc-source/vm-bmc-mock.service /etc/systemd/system/vm-bmc-mock.service

# The pinned application was compiled inside this image build.
. /tmp/bmc-image.env
case "$(uname -m)" in aarch64) expected_arch=arm64 ;; x86_64) expected_arch=amd64 ;; *) exit 1 ;; esac
[[ $(podman image inspect "$BMC_MOCK_IMAGE" --format '{{.Architecture}}') == "$expected_arch" ]]
podman image inspect "$BMC_MOCK_IMAGE" --format '{{.Id}}' >/tmp/bmc-image-id
install -d -m 0755 /etc/vm
cat /tmp/bmc-source/defaults.env /tmp/bmc-image.env >/etc/vm/bmc-defaults
install -m 0644 /tmp/bmc-image-id /etc/vm/bmc-image-id
install -m 0755 /tmp/bmc-source/first-boot.sh /usr/local/libexec/vm-first-boot
rm -f /tmp/bmc-image.env /tmp/bmc-image-id /tmp/vm-bmc-virsh
rm -rf /tmp/bmc-source

# Child builds and final VMs must see their own NoCloud instance identity.
cloud-init clean --logs
rm -f /var/lib/dbus/machine-id
truncate -s 0 /etc/machine-id

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

export DEBIAN_FRONTEND=noninteractive

cloud-init status --wait
apt-get update
apt-get install -y --no-install-recommends efi-shell-x64 mtools dosfstools
bash /tmp/companion-make-media /var/lib/companion-media
install -m 0644 /tmp/companion-media-http.service \
  /etc/systemd/system/companion-media-http.service
install -m 0755 /tmp/vm-first-boot /usr/local/libexec/vm-first-boot
rm -f /tmp/companion-make-media /tmp/companion-media-http.service /tmp/vm-first-boot
apt-get clean

cloud-init clean --logs
rm -f /var/lib/dbus/machine-id
truncate -s 0 /etc/machine-id

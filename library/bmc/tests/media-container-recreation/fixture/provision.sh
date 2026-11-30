#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

cloud-init status --wait
bash /tmp/recreation-make-media /var/lib/recreation-media
install -m 0644 /tmp/recreation-media-http.service \
  /etc/systemd/system/recreation-media-http.service
install -m 0755 /tmp/vm-first-boot /usr/local/libexec/vm-first-boot
rm -f /tmp/recreation-make-media /tmp/recreation-media-http.service /tmp/vm-first-boot

cloud-init clean --logs
rm -f /var/lib/dbus/machine-id
truncate -s 0 /etc/machine-id

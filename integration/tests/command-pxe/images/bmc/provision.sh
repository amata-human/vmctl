#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

export DEBIAN_FRONTEND=noninteractive

cloud-init status --wait
apt-get update
apt-get install -y --no-install-recommends curl
install -m 0755 /tmp/command-pxe-redfish /usr/local/bin/command-pxe-redfish
install -m 0755 /tmp/vm-bmc-virsh /usr/local/bin/vm-bmc-virsh
install -m 0644 /tmp/command-pxe-redfish.service /etc/systemd/system/command-pxe-redfish.service
systemctl daemon-reload
systemctl enable command-pxe-redfish.service
apt-get clean
cloud-init clean --logs
rm -f /var/lib/dbus/machine-id
truncate -s 0 /etc/machine-id

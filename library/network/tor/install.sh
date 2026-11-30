#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
[[ $EUID == 0 ]] || { echo 'ToR image installation requires root' >&2; exit 1; }
cloud-init status --wait
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends frr iproute2 jq
install -d -m 0755 /usr/local/libexec
install -m 0755 /tmp/vm-tor-configure-port /usr/local/libexec/vm-tor-configure-port
install -o frr -g frr -m 0640 /tmp/vm-tor-frr.conf /etc/frr/frr.conf
install -m 0644 /tmp/vm-tor-forwarding.conf /etc/sysctl.d/90-vm-tor-forwarding.conf
install -d -m 0755 /etc/systemd/networkd.conf.d
install -m 0644 /tmp/vm-tor-networkd.conf /etc/systemd/networkd.conf.d/90-vm-tor-routing.conf
sed -i 's/^bgpd=no$/bgpd=yes/' /etc/frr/daemons
vtysh -C -f /etc/frr/frr.conf
systemctl enable frr.service
sysctl -p /etc/sysctl.d/90-vm-tor-forwarding.conf
systemctl restart frr
systemctl is-active --quiet frr
vtysh -c 'show version'
cloud-init clean --logs
rm -f /var/lib/dbus/machine-id
truncate -s 0 /etc/machine-id

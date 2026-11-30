#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_LIBRARY_TEST_VM_BINARY:?VM_LIBRARY_TEST_VM_BINARY is required}"
: "${VM_LIBRARY_TEST_STATE_DIR:?VM_LIBRARY_TEST_STATE_DIR is required}"
: "${VM_LIBRARY_TEST_HELPERS:?VM_LIBRARY_TEST_HELPERS is required}"

# shellcheck source=/dev/null
. "$VM_LIBRARY_TEST_HELPERS"

vm() {
  "$VM_LIBRARY_TEST_VM_BINARY" --state-dir "$VM_LIBRARY_TEST_STATE_DIR" "$@"
}

library_test_task 'validate DHCP image layers' \
  validate_library_image_layers library/dhcp-amd64:latest 2 'DHCP image'
library_test_task 'wait for DHCP service' wait_for_guest_service dhcp dnsmasq
library_test_task 'validate DHCP server configuration' vm shell dhcp -- sh -ceu '
  grep -Fq "dhcp-option=option:router,10.83.0.9" /etc/dnsmasq.d/vm.conf
  grep -Fq "dhcp-option=option:dns-server,10.83.0.8" /etc/dnsmasq.d/vm.conf
  grep -Fq "server=10.83.0.9" /etc/dnsmasq.d/vm.conf
  grep -Fq "dhcp-boot=boot.ipxe,pxe-server,10.83.0.7" /etc/dnsmasq.d/vm.conf
  grep -Fiq "02:00:00:83:00:10" /var/lib/misc/dnsmasq.leases
'
library_test_task 'validate DHCP client lease' vm shell client -- sh -ceu '
  ip -4 -o address show | grep -Eq "10\\.83\\.0\\.[0-9]+/24"
  ip route show default | grep -Fq "via 10.83.0.9"
'
library_test_task 'reconfigure DHCP server network without a DHCP client' vm shell dhcp -- sh -ceu '
  interface=$(ip -o -4 address show | awk '\''$4 == "10.83.0.8/24" {print $2; exit}'\'')
  test -n "$interface"
  sudo networkctl reconfigure "$interface"
  attempt=0
  until ip -4 -o address show dev "$interface" | grep -Fq "10.83.0.8/24"; do
    attempt=$((attempt + 1))
    test "$attempt" -lt 50
    sleep 0.1
  done
  ip -4 route show default dev "$interface" | grep -Fq "via 10.83.0.9"
  ! ip -4 -o address show dev "$interface" | grep -Fq " dynamic "
  ! ip -4 route show dev "$interface" | grep -Fq "proto dhcp"
'

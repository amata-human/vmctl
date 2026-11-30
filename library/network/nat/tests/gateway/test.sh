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

library_test_task 'validate NAT image layers' \
  validate_library_image_layers library/nat-amd64:latest 2 'NAT image'
library_test_task 'wait for NAT nftables service' \
  wait_for_guest_service nat nftables
library_test_task 'wait for NAT resolver service' \
  wait_for_guest_service nat systemd-resolved
library_test_task 'validate NAT gateway configuration' vm shell nat -- sh -ceu '
  test "$(sysctl -n net.ipv4.ip_forward)" = 1
  ip -o -4 address show | grep -Fq "10.84.0.9/24"
  grep -Fq "DNSStubListenerExtra=10.84.0.9" /etc/systemd/resolved.conf.d/vm-internal.conf
  sudo nft list ruleset | grep -Fq masquerade
'
library_test_task 'reconfigure NAT internal network without DHCP' vm shell nat -- sh -ceu '
  interface=$(cat /run/vm-library-network-internal)
  sudo networkctl reconfigure "$interface"
  attempt=0
  until ip -4 -o address show dev "$interface" | grep -Fq "10.84.0.9/24"; do
    attempt=$((attempt + 1))
    test "$attempt" -lt 50
    sleep 0.1
  done
  ! ip -4 -o address show dev "$interface" | grep -Fq " dynamic "
  ! ip -4 route show dev "$interface" | grep -Fq "proto dhcp"
'

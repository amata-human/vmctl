#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_LIBRARY_TEST_VM_BINARY:?VM_LIBRARY_TEST_VM_BINARY is required}"
: "${VM_LIBRARY_TEST_STATE_DIR:?VM_LIBRARY_TEST_STATE_DIR is required}"
: "${VM_LIBRARY_TEST_STACK:?VM_LIBRARY_TEST_STACK is required}"
: "${VM_LIBRARY_TEST_HELPERS:?VM_LIBRARY_TEST_HELPERS is required}"

# shellcheck source=/dev/null
. "$VM_LIBRARY_TEST_HELPERS"

vm() {
  "$VM_LIBRARY_TEST_VM_BINARY" --state-dir "$VM_LIBRARY_TEST_STATE_DIR" "$@"
}

wait_for_network_services() {
  library_test_task 'wait for composed DHCP service' \
    wait_for_guest_service dhcp dnsmasq
  library_test_task 'wait for composed NAT firewall service' \
    wait_for_guest_service nat nftables
  library_test_task 'wait for composed NAT resolver service' \
    wait_for_guest_service nat systemd-resolved
  library_test_task 'wait for composed PXE HTTP service' \
    wait_for_guest_service pxe nginx
  library_test_task 'wait for composed PXE TFTP service' \
    wait_for_guest_service pxe tftpd-hpa
}

library_test_task 'report composed network stack status' \
  vm stack ps -f "$VM_LIBRARY_TEST_STACK"
wait_for_network_services
library_test_task 'validate composed NAT address remains static' vm shell nat -- sh -ceu '
  interface=$(cat /run/vm-library-network-internal)
  ip -4 -o address show dev "$interface" | grep -Fq "10.88.0.1/24"
  ! ip -4 -o address show dev "$interface" | grep -Fq " dynamic "
  ! ip -4 route show dev "$interface" | grep -Fq "proto dhcp"
'
library_test_task 'validate composed PXE address remains static' vm shell pxe -- sh -ceu '
  interface=$(ip -o -4 address show | awk '\''$4 == "10.88.0.2/24" {print $2; exit}'\'')
  test -n "$interface"
  ! ip -4 -o address show dev "$interface" | grep -Fq " dynamic "
  ! ip -4 route show dev "$interface" | grep -Fq "proto dhcp"
'
library_test_task 'validate composed DHCP address remains static' vm shell dhcp -- sh -ceu '
  interface=$(ip -o -4 address show | awk '\''$4 == "10.88.0.3/24" {print $2; exit}'\'')
  test -n "$interface"
  ! ip -4 -o address show dev "$interface" | grep -Fq " dynamic "
  ! ip -4 route show dev "$interface" | grep -Fq "proto dhcp"
'
library_test_task 'validate composed client networking' vm shell client -- sh -ceu '
  ip route show default | grep -Fq "via 10.88.0.1"
  getent ahostsv4 archive.ubuntu.com >/dev/null
  python3 -c '\''import urllib.request; urllib.request.urlopen("http://10.88.0.2/autoinstall/meta-data", timeout=10).read()'\''
'
library_test_task 'validate composed DHCP lease' vm shell dhcp -- sh -ceu '
  grep -Fiq "02:00:00:88:00:10" /var/lib/misc/dnsmasq.leases
'
library_test_task 'validate composed PXE request' vm shell pxe -- \
  sudo grep -Fq 'GET /autoinstall/meta-data' /var/log/nginx/access.log

library_test_task 'stop composed network stack' \
  vm stack stop -f "$VM_LIBRARY_TEST_STACK"
library_test_task 'restart composed network stack' \
  vm stack up -f "$VM_LIBRARY_TEST_STACK"
wait_for_network_services
library_test_task 'validate composed addresses after restart' vm shell nat -- sh -ceu '
  ip -4 -o address show | grep -Fq "10.88.0.1/24"
'
library_test_task 'validate DHCP address after restart' vm shell dhcp -- sh -ceu '
  ip -4 -o address show | grep -Fq "10.88.0.3/24"
'
library_test_task 'validate PXE address after restart' vm shell pxe -- sh -ceu '
  ip -4 -o address show | grep -Fq "10.88.0.2/24"
'
library_test_task 'validate client reachability after restart' \
  vm shell client -- ping -c 3 10.88.0.1

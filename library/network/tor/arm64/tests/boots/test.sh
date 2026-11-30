#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
: "${VM_LIBRARY_TEST_VM_BINARY:?VM_LIBRARY_TEST_VM_BINARY is required}"
: "${VM_LIBRARY_TEST_STATE_DIR:?VM_LIBRARY_TEST_STATE_DIR is required}"
: "${VM_LIBRARY_TEST_HELPERS:?VM_LIBRARY_TEST_HELPERS is required}"
source "$VM_LIBRARY_TEST_HELPERS"
vm() {
  "$VM_LIBRARY_TEST_VM_BINARY" --state-dir "$VM_LIBRARY_TEST_STATE_DIR" "$@"
}
library_test_task 'validate ToR image layers' \
  validate_library_image_layers library/tor-arm64:latest 2 'ToR arm64'
library_test_task 'wait for preinstalled FRR' wait_for_guest_service tor frr
library_test_task 'validate generic ToR capability' vm shell tor -- sh -ceu '
  test "$(uname -m)" = aarch64
  test -x /usr/local/libexec/vm-tor-configure-port
  dpkg-query -W frr
  sudo vtysh -c "show version"
  pgrep -x bgpd >/dev/null
  test "$(sysctl -n net.ipv4.ip_forward)" = 1
  test "$(sysctl -n net.ipv6.conf.all.forwarding)" = 1
  test "$(sysctl -n net.ipv4.conf.all.rp_filter)" = 0
  config=$(sudo vtysh -c "show running-config")
  if printf "%s\n" "$config" | grep -Eq "^(router bgp|interface )"; then
    echo "generic ToR contains site routing configuration" >&2
    exit 1
  fi
  test ! -e /etc/systemd/system/nico-local-fabric.service
'
library_test_task 'restart stock FRR' vm shell tor -- sudo systemctl restart frr
library_test_task 'wait for restarted FRR' wait_for_guest_service tor frr
library_test_task 'verify restarted FRR responds' vm shell tor -- sudo vtysh -c 'show version'
library_test_task 'preserve routing state across networkd restart' \
  vm shell tor -- sudo env VM_TOR_ROUTING_TEST=1 bash -s \
  <"$(dirname -- "${BASH_SOURCE[0]}")/../../../tests/preserve-routing.sh"

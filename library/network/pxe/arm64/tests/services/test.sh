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

library_test_task 'validate PXE image layers' \
  validate_library_image_layers library/pxe-arm64:latest 2 'PXE image'
library_test_task 'wait for PXE HTTP service' wait_for_guest_service pxe nginx
library_test_task 'wait for PXE TFTP service' wait_for_guest_service pxe tftpd-hpa
library_test_task 'validate PXE service content' vm shell pxe -- sudo sh -ceu '
  . /etc/vm/environment
  grep -Fq "http://10.85.0.9/vmlinuz" /srv/tftp/boot.ipxe
  grep -Fq -- "$VM_SSH_AUTHORIZED_KEY" /srv/http/autoinstall/user-data
  test ! -e /srv/http/vm-authorized-key
  grep -Fq "url=http://10.85.0.9/ubuntu-26.04-live-server-arm64.iso" /srv/tftp/boot.ipxe
  test -s /srv/http/ubuntu-26.04-live-server-arm64.iso
  test -s /srv/http/vmlinuz
  test -s /srv/http/initrd
  python3 -c '\''import urllib.request; urllib.request.urlopen("http://10.85.0.9/autoinstall/meta-data", timeout=10).read()'\''
'
library_test_task 'reconfigure PXE network without DHCP' vm shell pxe -- sh -ceu '
  interface=$(ip -o -4 address show | awk '\''$4 == "10.85.0.9/24" {print $2; exit}'\'')
  test -n "$interface"
  sudo networkctl reconfigure "$interface"
  attempt=0
  until ip -4 -o address show dev "$interface" | grep -Fq "10.85.0.9/24"; do
    attempt=$((attempt + 1))
    test "$attempt" -lt 50
    sleep 0.1
  done
  ip -4 route show default dev "$interface" | grep -Fq "via 10.85.0.8"
  ! ip -4 -o address show dev "$interface" | grep -Fq " dynamic "
  ! ip -4 route show dev "$interface" | grep -Fq "proto dhcp"
'

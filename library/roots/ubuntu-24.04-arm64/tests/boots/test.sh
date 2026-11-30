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

library_test_task 'validate arm64 root image layers' \
  validate_library_image_layers library/ubuntu-24.04-arm64:latest 1 'arm64 root'
library_test_task 'wait for arm64 SSH-over-vsock service' \
  wait_for_guest_service root vm-vsock-ssh.service
library_test_task 'validate arm64 root image' vm shell root -- sh -ceu '
  . /etc/os-release
  test "$VERSION_ID" = 24.04
  test "$(uname -m)" = aarch64
'
library_test_task 'validate host namespace selection with a private PID namespace' \
  vm shell root -- sudo unshare --net --pid --fork -- sh -ceu '
    test ! -e /proc/sys/net/ipv4/neigh/default/base_reachable_time_ms
    chroot / nsenter -t 1 -n sh -ceu \
      "test -r /proc/sys/net/ipv4/neigh/default/base_reachable_time_ms"
  '

library_test_task 'refresh ARM64 package indexes after cloud-init source regeneration' \
  vm shell root -- sudo sh -ceu '
    cloud-init status --wait
    apt-get -o APT::Update::Error-Mode=any update
  '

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
  validate_library_image_layers library/ubuntu-26.04-arm64:latest 1 'arm64 root'
library_test_task 'wait for arm64 SSH-over-vsock service' \
  wait_for_guest_service root sshd-vsock.socket
library_test_task 'validate arm64 root image' vm shell root -- sh -ceu '
  . /etc/os-release
  test "$VERSION_ID" = 26.04
  test "$(uname -m)" = aarch64
'

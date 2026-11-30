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

library_test_task 'validate ARM64 BMC image layers' \
  validate_library_image_layers library/bmc-arm64:latest 2 'ARM64 BMC image'
library_test_task 'validate ARM64 BMC image' vm shell bmc -- sudo sh -ceu '
  test "$(uname -m)" = aarch64
  command -v podman >/dev/null
  test -x /usr/local/libexec/vm-bmc-virsh
  systemctl is-active --quiet vm-bmc-mock.service
  curl --fail --silent --show-error --insecure https://127.0.0.1/redfish/v1/ >/dev/null
  . /etc/vm/bmc-defaults
  podman image exists "$BMC_MOCK_IMAGE"
'

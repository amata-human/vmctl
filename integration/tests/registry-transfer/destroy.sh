#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
: "${VM_INTEGRATION_VM_BINARY:?VM_INTEGRATION_VM_BINARY is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly VM_BINARY="$VM_INTEGRATION_VM_BINARY"
readonly REGISTRY_HOST="127.0.0.1:55092"
readonly IMAGE_BUILD_DIR="$TEST_DIR/images/large"

vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

status=0
if [[ -f "${XDG_CONFIG_HOME:?XDG_CONFIG_HOME is required}/vm/registry-auth.json" ]]; then
  vm image logout "$REGISTRY_HOST" >/dev/null || status=$?
fi
vm stack down --force --remove-orphans -f "$TEST_DIR/vm.yaml" || status=$?
if ! rm -rf -- "$IMAGE_BUILD_DIR/output"; then
  status=1
fi
exit "$status"

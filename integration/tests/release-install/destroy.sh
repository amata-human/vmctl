#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
: "${VM_INTEGRATION_VM_BINARY:?VM_INTEGRATION_VM_BINARY is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly VM_BINARY="$VM_INTEGRATION_VM_BINARY"
readonly RUNTIME_STATE="/home/vm/integration/.state/release-install/runtime"
readonly GUEST_STACK="/home/vm/integration/tests/release-install/workload.yaml"

outer_vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

status=0
if outer_vm shell candidate -- test -x /usr/local/bin/vm >/dev/null 2>&1; then
  outer_vm shell candidate -- /usr/local/bin/vm \
    --state-dir "$RUNTIME_STATE" stack down --force --remove-orphans \
    -f "$GUEST_STACK" || status=$?
  outer_vm shell candidate -- /usr/local/bin/vm setup --uninstall \
    || status=$?
fi
outer_vm stack down --force --remove-orphans -f "$TEST_DIR/vm.yaml" \
  || status=$?
exit "$status"

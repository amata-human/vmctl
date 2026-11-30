#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
: "${VM_INTEGRATION_VM_BINARY:?VM_INTEGRATION_VM_BINARY is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly VM_BINARY="$VM_INTEGRATION_VM_BINARY"
readonly EXAMPLE_DIR=/home/vm/examples/k8s-vm-runtime

outer_vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

status=0
if outer_vm shell kube-host -- true >/dev/null 2>&1; then
  outer_vm shell kube-host -- \
    env KUBE_SUDO=1 "$EXAMPLE_DIR/down.sh" || status=$?
fi
outer_vm stack down --force --remove-orphans \
  -f "$TEST_DIR/vm.yaml" || status=$?
exit "$status"

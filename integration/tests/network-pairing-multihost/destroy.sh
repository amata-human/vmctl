#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
: "${VM_INTEGRATION_VM_BINARY:?VM_INTEGRATION_VM_BINARY is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly VM_BINARY="$VM_INTEGRATION_VM_BINARY"
readonly NESTED_STATE="/home/vm/integration/.state/network-pairing-multihost"

outer_vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

remove_pair() {
  local machine=$1
  if outer_vm shell "$machine" -- sudo -n /usr/local/bin/vm \
      --state-dir "$NESTED_STATE" network pair remove fabric \
      >/dev/null 2>&1; then
    return
  fi
  outer_vm shell "$machine" -- /usr/local/bin/vm \
    --state-dir "$NESTED_STATE" network pair cancel fabric \
    >/dev/null 2>&1 || true
}

stack_down() {
  local machine=$1 stack_file=$2
  outer_vm shell "$machine" -- /usr/local/bin/vm \
    --state-dir "$NESTED_STATE" stack down --force --remove-orphans \
    -f "/home/vm/integration/tests/network-pairing-multihost/$stack_file"
}

status=0
remove_pair site-a
remove_pair site-b
stack_down site-c site-c.yaml || status=$?
stack_down site-b site-b.yaml || status=$?
stack_down site-a site-a.yaml || status=$?
outer_vm stack down --force --remove-orphans -f "$TEST_DIR/vm.yaml" \
  || status=$?
exit "$status"

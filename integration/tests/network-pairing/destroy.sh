#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly VM_BINARY="${VM_INTEGRATION_VM_BINARY:-/usr/local/bin/vm}"
readonly SITE_A_STATE="$VM_INTEGRATION_STATE_DIR/site-a"
readonly SITE_B_STATE="$VM_INTEGRATION_STATE_DIR/site-b"

vm_for() {
  local state_dir=$1
  shift
  "$VM_BINARY" --state-dir "$state_dir" "$@"
}

remove_pair() {
  local state_dir=$1
  if sudo -n "$VM_BINARY" --state-dir "$state_dir" \
      network pair remove fabric >/dev/null 2>&1; then
    return
  fi
  vm_for "$state_dir" network pair cancel fabric >/dev/null 2>&1 || true
}

remove_pair "$SITE_A_STATE"
remove_pair "$SITE_B_STATE"

status=0
vm_for "$SITE_B_STATE" stack down --force --remove-orphans \
  -f "$TEST_DIR/peer.yaml" || status=$?
vm_for "$SITE_A_STATE" stack down --force --remove-orphans \
  -f "$TEST_DIR/vm.yaml" || status=$?
exit "$status"

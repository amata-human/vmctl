#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly VM_BINARY="${VM_INTEGRATION_VM_BINARY:-/usr/local/bin/vm}"

inspect=$(sudo "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" \
  network inspect fabric 2>/dev/null || true)
network_interface=$(awk '$1 == "VM" && $2 == "INTERFACE" {print $3}' <<<"$inspect")
if [[ -n "$network_interface" ]]; then
  sudo ip link delete "$network_interface" >/dev/null 2>&1 || true
fi
sudo "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" \
  network unexport fabric >/dev/null 2>&1 || true
"$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" stack down \
  --force --remove-orphans -f "$TEST_DIR/vm.yaml"

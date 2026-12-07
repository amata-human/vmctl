#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
fixture_dir=$TEST_DIR
if [[ "$(uname -m)" == aarch64 ]]; then
  fixture_dir="$VM_INTEGRATION_STATE_DIR/command-pxe-arm64"
fi
readonly VM_BINARY="${VM_INTEGRATION_VM_BINARY:-/usr/local/bin/vm}"

peers_file="$VM_INTEGRATION_STATE_DIR/command-pxe-peers.yaml"
if [[ -f "$peers_file" ]]; then
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" stack down --force -f "$peers_file"
  rm "$peers_file"
fi

"$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" stack down \
  --force --remove-orphans -f "$fixture_dir/vm.yaml"

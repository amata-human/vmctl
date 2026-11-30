#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly VM_BINARY="${VM_INTEGRATION_VM_BINARY:-/usr/local/bin/vm}"
readonly PROJECT_DIR="$VM_INTEGRATION_STATE_DIR/project"
readonly STATE_DIR="$PROJECT_DIR/.state"

install -d -m 0700 "$PROJECT_DIR" "$STATE_DIR"
install -m 0600 "$TEST_DIR/project/.vm.cfg" "$PROJECT_DIR/.vm.cfg"

"$VM_BINARY" --state-dir "$STATE_DIR" ps >/dev/null

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${REPOSITORY_DIR:?REPOSITORY_DIR is required}"

expected_binary="$REPOSITORY_DIR/build/bin/vm-library-vmctl-dev-expected"
install -d -m 0755 "$(dirname -- "$expected_binary")"
(
  cd -- "$REPOSITORY_DIR"
  GOTOOLCHAIN=go1.26.10 CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -buildvcs=false -trimpath \
    -o "$expected_binary" ./cmd/vm
)
export VM_LIBRARY_VMCTL_DEV_SHA256
VM_LIBRARY_VMCTL_DEV_SHA256=$(sha256sum "$expected_binary" | awk '{ print $1 }')

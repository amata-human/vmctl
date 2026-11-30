#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${REPOSITORY_DIR:?REPOSITORY_DIR is required}"
: "${TEST_DIR:?TEST_DIR is required}"

redfish_binary="$REPOSITORY_DIR/build/bin/vm-library-redfish"
install -d -m 0755 "$(dirname -- "$redfish_binary")"
(
  cd -- "$REPOSITORY_DIR"
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -o "$redfish_binary" \
    ./library/bmc/tests/redfish-power/cmd/redfish
)
export PKR_VAR_library_redfish_binary="$redfish_binary"

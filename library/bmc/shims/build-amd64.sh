#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$SCRIPT_DIR/../../.." && pwd)"
readonly OUTPUT_DIR=${1:-"$REPOSITORY_DIR/build/linux-amd64"}

install -d -m 0755 "$OUTPUT_DIR"

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
  -buildvcs=false -trimpath -ldflags='-s -w' \
  -o "$OUTPUT_DIR/vm-bmc-virsh" \
  "$REPOSITORY_DIR/library/bmc/shims/virsh/cmd/vm-bmc-virsh"

printf 'Built AMD64 BMC shim in %s.\n' "$OUTPUT_DIR"

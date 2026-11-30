#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly IMAGE_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$IMAGE_DIR/../../../.." && pwd)"
readonly SOURCE_DIR="$IMAGE_DIR/build/source"

rm -rf -- "$SOURCE_DIR"
install -d -m 0755 "$SOURCE_DIR"
cp -a -- "$REPOSITORY_DIR/cmd" "$REPOSITORY_DIR/internal" \
  "$REPOSITORY_DIR/pkg" "$REPOSITORY_DIR/schema" "$REPOSITORY_DIR/devicesdk.go" \
  "$REPOSITORY_DIR/go.mod" "$REPOSITORY_DIR/go.sum" "$SOURCE_DIR/"

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

# make-media.sh OUTDIR: write three 1-MiB images with distinct content, so the
# test can tell the inserted media apart by their SHA-256 digests.
set -euo pipefail

readonly OUT=${1:?usage: make-media.sh OUTDIR}
install -d -m 0755 "$OUT"
for name in os config replacement; do
  yes "$name" | head -c 1048576 >"$OUT/$name.img"
done
chmod 0644 "$OUT"/*.img

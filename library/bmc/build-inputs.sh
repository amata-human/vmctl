#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
# Materialize source inputs only; compilation belongs to the image recipe.
set -euo pipefail
[[ $# -le 1 ]] || { echo "usage: $0 [amd64|arm64]" >&2; exit 2; }
image_dir=$(cd -- "$(dirname -- "$0")" && pwd)
case ${1:-amd64} in
  amd64) recipe=$image_dir/build ;;
  arm64) recipe=$image_dir/arm64/build ;;
  *) echo 'BMC architecture must be amd64 or arm64' >&2; exit 2 ;;
esac
python3 "$image_dir/stage-source.py" "$recipe"

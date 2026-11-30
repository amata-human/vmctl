#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
# Run inside the image builder; all input paths belong to the staged module.
set -euo pipefail
[[ $# == 4 || $# == 5 ]] || { echo 'usage: image-build-go.sh SOURCE GOARCH OUTPUT PACKAGE [MODULE_DIR]' >&2; exit 2; }
source_dir=$(realpath "$1")
arch=$2
output=$3
package=$4
module_dir=${5:-.}
if ! command -v go >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends golang-go ca-certificates
fi
export GOTOOLCHAIN=$(cat "$source_dir/go-toolchain")
[[ $GOTOOLCHAIN =~ ^go[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo 'invalid pinned Go toolchain' >&2; exit 1; }
export GOCACHE=/tmp/vmctl-go-cache/build GOMODCACHE=/tmp/vmctl-go-cache/modules
export GOOS=linux GOARCH=$arch CGO_ENABLED=${CGO_ENABLED:-0}
export GOWORK=off
mkdir -p "$(dirname "$output")"
go -C "$source_dir/$module_dir" build -mod=readonly -buildvcs=false -trimpath -o "$output" "$package"

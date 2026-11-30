#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
source_dir=$(cd -- "$(dirname -- "$0")" && pwd)
case $(uname -m) in
  aarch64) architecture=arm64 ;;
  x86_64) architecture=amd64 ;;
  *) echo 'unsupported BMC build architecture' >&2; exit 1 ;;
esac
bash "$source_dir/go-source/image-build-go.sh" "$source_dir/go-source" "$architecture" \
  /tmp/vm-bmc-virsh ./library/bmc/shims/virsh/cmd/vm-bmc-virsh
image_reference=$(sh "$source_dir/bmc-mock/image-reference.sh" localhost/vm-library)
BMC_MOCK_PLATFORM="linux/$architecture" BMC_MOCK_CONTAINER_ENGINE=podman \
  sh "$source_dir/bmc-mock/build.sh" "$image_reference" --local
printf "BMC_MOCK_IMAGE='%s'\n" "$image_reference" > /tmp/bmc-image.env
# Keep the final tagged application image; discard unused intermediate layers.
podman image prune --force
rm -rf /tmp/vmctl-go-cache

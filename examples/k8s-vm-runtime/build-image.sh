#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

example_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$example_dir/../.." && pwd)
image=${VM_K8S_IMAGE:-vm-runtime:dev}
vm_binary=$(command -v "${VM_BIN:-vm}")

docker_command() {
  if docker info >/dev/null 2>&1; then
    docker "$@"
    return
  fi
  sudo docker "$@"
}

context=$(mktemp -d "${TMPDIR:-/tmp}/vm-k8s-image.XXXXXX")
archive=$(mktemp "${TMPDIR:-/tmp}/vm-k8s-image.XXXXXX.tar")
cleanup() {
  local status=$?
  trap - EXIT
  rm -rf -- "$context"
  rm -f -- "$archive"
  exit "$status"
}
trap cleanup EXIT

install -m 0755 "$vm_binary" "$context/vm"
install -m 0644 "$example_dir/Dockerfile" "$context/Dockerfile"
install -m 0755 \
  "$example_dir/entrypoint.sh" \
  "$example_dir/nico-services.sh" \
  "$example_dir/vm-as-owner" \
  "$context"
tar -C "$repo_root" \
  --exclude='*/output' \
  --exclude='*/output/*' \
  --exclude='*/packer-manifest.json' \
  -cf - library | tar -C "$context" -xf -

docker_command build --tag "$image" --file "$context/Dockerfile" "$context"
docker_command save "$image" >"$archive"
sudo microk8s ctr image import "$archive"

printf 'built and loaded %s into MicroK8s\n' "$image"

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
# shellcheck source=common.sh
. "$(dirname -- "${BASH_SOURCE[0]}")/common.sh"
# shellcheck source=../../scripts/lib.sh
. "$TEST_DIR/../../scripts/lib.sh"

[[ -r /dev/kvm && -w /dev/kvm ]] || {
  echo 'Native PCI device acceptance requires usable KVM.' >&2
  exit 1
}
copy_identity "$LOCAL_STATE"
copy_identity "$LEFT_STATE"
copy_identity "$RIGHT_STATE"

# Local disposable hosts may import an image exported by vm instead of using
# registry credentials. CI always consumes its published digest-pinned root.
if [[ -n ${VM_INTEGRATION_DEVICE_ROOT_ARCHIVE:-} && ${GITHUB_ACTIONS:-} != true ]]; then
  vm_for "$LOCAL_STATE" image import --tag "$IMAGE_TAG" "$VM_INTEGRATION_DEVICE_ROOT_ARCHIVE"
elif [[ $device_arch == amd64 ]]; then
  pull_amd64_library_root "$VM_BINARY" "$LOCAL_STATE"
else
  echo 'ARM device acceptance requires VM_INTEGRATION_DEVICE_ROOT_ARCHIVE exported from library/ubuntu-26.04-arm64:latest.' >&2
  exit 1
fi
cc -O2 -Wall -Wextra -Werror -static -o "$VM_INTEGRATION_STATE_DIR/doorbell-check" "$TEST_DIR/check.c"
vm_for "$LOCAL_STATE" stack up -f "$LOCAL_STACK"

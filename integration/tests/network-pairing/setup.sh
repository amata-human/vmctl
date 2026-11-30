#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=../../scripts/lib.sh
. "$TEST_DIR/../../scripts/lib.sh"
readonly VM_BINARY="${VM_INTEGRATION_VM_BINARY:-/usr/local/bin/vm}"
readonly SITE_A_STATE="$VM_INTEGRATION_STATE_DIR/site-a"
readonly SITE_B_STATE="$VM_INTEGRATION_STATE_DIR/site-b"
readonly IMAGE_TAG="integration/network-pairing/node"

if [[ "${VM_INTEGRATION_PACKER_LOG:-}" == 1 ]]; then
  export PACKER_LOG=1
fi

vm_a() {
  "$VM_BINARY" --state-dir "$SITE_A_STATE" "$@"
}

vm_b() {
  "$VM_BINARY" --state-dir "$SITE_B_STATE" "$@"
}

install -d -m 0700 "$SITE_A_STATE" "$SITE_B_STATE"
pull_amd64_library_root "$VM_BINARY" "$SITE_A_STATE"
vm_a stack validate -f "$TEST_DIR/vm.yaml"
vm_b stack validate -f "$TEST_DIR/peer.yaml"

vm_a build -t "$IMAGE_TAG" "$TEST_DIR/images/node"

install -d -m 0700 "$SITE_B_STATE/ssh"
install -m 0600 "$SITE_A_STATE/ssh/identity" \
  "$SITE_B_STATE/ssh/identity"
install -m 0644 "$SITE_A_STATE/ssh/identity.pub" \
  "$SITE_B_STATE/ssh/identity.pub"

vm_a image export "$IMAGE_TAG" --output - \
  | vm_b image import --tag "$IMAGE_TAG" -

vm_a stack up -f "$TEST_DIR/vm.yaml"
vm_b stack up -f "$TEST_DIR/peer.yaml"

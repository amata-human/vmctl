#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly VM_BINARY="${VM_INTEGRATION_VM_BINARY:-vm}"
readonly LOCAL_STATE="$VM_INTEGRATION_STATE_DIR/local"
readonly LEFT_STATE="$VM_INTEGRATION_STATE_DIR/left"
readonly RIGHT_STATE="$VM_INTEGRATION_STATE_DIR/right"
readonly DEVICE_NAME=integration-devices/doorbell
case $(uname -m) in
  x86_64) device_arch=amd64; stack_suffix='' ;;
  aarch64) device_arch=arm64; stack_suffix=-arm64 ;;
  *) echo 'Native PCI device acceptance requires x86_64 or aarch64.' >&2; exit 1 ;;
esac
readonly IMAGE_TAG="library/ubuntu-26.04-${device_arch}:latest"
readonly LOCAL_STACK="$TEST_DIR/vm${stack_suffix}.yaml"
readonly REGIONS_STACK="$TEST_DIR/regions${stack_suffix}.yaml"
readonly VPD_STACK="$TEST_DIR/vpd${stack_suffix}.yaml"
readonly MEMBERSHIP_STACK="$TEST_DIR/membership${stack_suffix}.yaml"
readonly MULTIPLE_STACK="$TEST_DIR/multiple${stack_suffix}.yaml"
readonly LEFT_STACK="$TEST_DIR/left${stack_suffix}.yaml"
readonly RIGHT_STACK="$TEST_DIR/right${stack_suffix}.yaml"

vm_for() {
  local state=$1
  shift
  "$VM_BINARY" --state-dir "$state" "$@"
}

copy_identity() {
  local state=$1
  install -d -m 0700 "$state/ssh"
  install -m 0600 "$VM_INTEGRATION_STATE_DIR/ssh/identity" "$state/ssh/identity"
  install -m 0644 "$VM_INTEGRATION_STATE_DIR/ssh/identity.pub" "$state/ssh/identity.pub"
}

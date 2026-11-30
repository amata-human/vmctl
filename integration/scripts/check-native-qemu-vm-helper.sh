#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail

readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
if ! rg -Fq \
  'sudo /usr/local/bin/vm host setup --apply --native-devices --user-id 1000 --accept-all' \
  "$SCRIPT_DIR/test-native-qemu-vm.sh"; then
  printf 'Native QEMU L1 setup must accept all package-manager prompts.\n' >&2
  exit 1
fi
if ! rg -Fq 'ensure_vm_identity "$STATE_DIR"' "$SCRIPT_DIR/test-native-qemu-vm.sh" \
  || ! rg -Fq 'wait_for_package_manager' "$SCRIPT_DIR/test-native-qemu-vm.sh" \
  || ! rg -Fq 'VM_INTEGRATION_SSH_AUTHORIZED_KEY=' "$SCRIPT_DIR/test-native-qemu-vm.sh" \
  || ! rg -Fq 'VM_INTEGRATION_SSH_AUTHORIZED_KEY:' "$SCRIPT_DIR/test-native-qemu-vm.sh" \
  || ! rg -Fq 'env: VM_INTEGRATION_SSH_AUTHORIZED_KEY' "$SCRIPT_DIR/test-native-qemu-vm.sh"; then
  printf 'Native QEMU L1 test must pass its managed SSH public key through the guest environment.\n' >&2
  exit 1
fi

output=$(mktemp)
trap 'rm -f -- "$output"' EXIT

status=0
bash "$SCRIPT_DIR/test-native-qemu-vm.sh" alpine-3.22 /tmp/unused-native-qemu-artifact \
  >"$output" 2>&1 || status=$?
if [[ "$status" != 2 ]] || ! rg -q \
  '^BASE must be debian-13, ubuntu-22.04, ubuntu-24.04, ubuntu-26.04, or rocky-10.2\.' "$output"; then
  cat "$output" >&2
  printf 'Unknown base was not rejected with the expected usage error.\n' >&2
  exit 1
fi

printf 'Native QEMU test helper checks passed.\n'

readonly NATIVE_BUILD_SCRIPT="$SCRIPT_DIR/../../scripts/build-native-qemu-container.sh"
if ! rg -Fq 'docker exec "${config_args[@]}" "$container" /usr/local/bin/vm host deps "${dependency_args[@]}"' \
    "$NATIVE_BUILD_SCRIPT" \
  || ! rg -Fq 'dependency_args=(--install --accept-all)' "$NATIVE_BUILD_SCRIPT" \
  || ! rg -Fq 'dependency_args+=(--native-devices)' "$NATIVE_BUILD_SCRIPT"; then
  printf 'Container native artifact builds must use vm host deps with native-device dependencies accepted.\n' >&2
  exit 1
fi

if ! rg -Fq 'GUEST_VM_BINARY=${VM_INTEGRATION_GUEST_VM_BINARY:-$VM_BINARY}' \
    "$SCRIPT_DIR/test-native-qemu-vm.sh" \
  || ! rg -Fq '"$(dirname -- "$GUEST_VM_BINARY")"' "$SCRIPT_DIR/test-native-qemu-vm.sh"; then
  printf 'Native QEMU L1 tests must allow injecting the checkout vm into the guest while using the installed host vm.\n' >&2
  exit 1
fi

printf 'Container host-dependency command checks passed.\n'

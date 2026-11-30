#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly VM_BINARY="${VM_INTEGRATION_VM_BINARY:-/usr/local/bin/vm}"

vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

vm_net_admin() {
  sudo -n setpriv \
    --reuid="$(id -u)" --regid="$(id -g)" --init-groups \
    --inh-caps=+net_admin --ambient-caps=+net_admin \
    env VM_DAEMON_CHILD=1 HOME="$HOME" \
      XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:?XDG_RUNTIME_DIR is required}" \
      "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

status=0
vm_net_admin stack down --force --remove-orphans \
  -f "$TEST_DIR/vm.yaml" || status=$?
for interface in admin-uplink fabric-uplink; do
  if ! sudo -n ip link show dev "$interface" >/dev/null 2>&1; then
    printf 'stack down removed externally owned interface %s\n' "$interface" >&2
    status=1
  fi
done

vm_net_admin stack down --force --remove-orphans \
  -f "$TEST_DIR/provider.yaml" || status=$?
for interface in admin-source fabric-source; do
  if ! sudo -n ip link show dev "$interface" >/dev/null 2>&1; then
    printf 'provider stack down removed externally owned interface %s\n' "$interface" >&2
    status=1
  fi
done

for interface in admin-uplink fabric-uplink; do
  sudo -n ip link delete "$interface" >/dev/null 2>&1 || true
done

exit "$status"

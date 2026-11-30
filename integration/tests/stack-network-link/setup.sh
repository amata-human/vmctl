#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=../../scripts/lib.sh
. "$TEST_DIR/../../scripts/lib.sh"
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

install -d -m 0700 "$VM_INTEGRATION_STATE_DIR"
pull_amd64_library_root "$VM_BINARY" "$VM_INTEGRATION_STATE_DIR"
vm stack validate -f "$TEST_DIR/provider.yaml"
vm stack validate -f "$TEST_DIR/vm.yaml"

"$REPOSITORY_DIR/scripts/build-local-library.sh" \
  "$VM_BINARY" "$VM_INTEGRATION_STATE_DIR" dhcp

for interface in admin-uplink fabric-uplink; do
  sudo -n ip link delete "$interface" >/dev/null 2>&1 || true
done
sudo -n ip link add admin-uplink type veth peer name admin-source
sudo -n ip link add fabric-uplink type veth peer name fabric-source
for interface in admin-uplink admin-source fabric-uplink fabric-source; do
  sudo -n ip link set dev "$interface" mtu 1500 up
done

# The daemon remains owned by the ordinary vm user. Link-owning stack commands
# run directly as that same user with only ambient CAP_NET_ADMIN added.
vm_net_admin stack up -f "$TEST_DIR/provider.yaml"
vm_net_admin stack up -f "$TEST_DIR/vm.yaml"

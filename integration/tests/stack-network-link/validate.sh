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

link_field() {
  local label=$1 network=$2
  vm network link inspect "$network" \
    | awk -v label="$label" \
        'index($0, label) == 1 {sub("^" label "[[:space:]]+", ""); print; exit}'
}

assert_client_networks() {
  local machine=$1 admin_mac=$2 fabric_mac=$3 private_mac=$4
  vm shell "$machine" -- sh -ceu '
    interface_for_mac() {
      wanted=$(printf "%s" "$1" | tr "A-F" "a-f")
      for address_file in /sys/class/net/*/address; do
        [ "$(cat "$address_file")" = "$wanted" ] || continue
        basename "$(dirname "$address_file")"
        return
      done
      return 1
    }

    admin=$(interface_for_mac "$1")
    fabric=$(interface_for_mac "$2")
    private=$(interface_for_mac "$3")
    ip -4 -o address show dev "$admin" scope global | grep -Eq "[[:space:]]10\\.91\\.0\\.[0-9]+/24"
    ip -4 -o address show dev "$fabric" scope global | grep -Eq "[[:space:]]10\\.92\\.0\\.[0-9]+/24"
    ! ip -4 -o address show dev "$private" scope global | grep -q .
  ' -- "$admin_mac" "$fabric_mac" "$private_mac"
}

vm stack ps -f "$TEST_DIR/provider.yaml"
vm stack ps -f "$TEST_DIR/vm.yaml"

for network in admin-provider fabric-provider admin fabric; do
  [[ "$(link_field RUNTIME "$network")" == ready ]]
done
[[ "$(link_field 'EXTERNAL INTERFACE' admin-provider)" == admin-source ]]
[[ "$(link_field 'EXTERNAL INTERFACE' fabric-provider)" == fabric-source ]]
[[ "$(link_field 'EXTERNAL INTERFACE' admin)" == admin-uplink ]]
[[ "$(link_field 'EXTERNAL INTERFACE' fabric)" == fabric-uplink ]]

admin_id=$(link_field ID admin)
fabric_id=$(link_field ID fabric)
vm_net_admin stack up -f "$TEST_DIR/vm.yaml"
[[ "$(link_field ID admin)" == "$admin_id" ]]
[[ "$(link_field ID fabric)" == "$fabric_id" ]]
[[ "$(link_field RUNTIME admin)" == ready ]]
[[ "$(link_field RUNTIME fabric)" == ready ]]

assert_client_networks client-a \
  02:00:00:91:00:10 02:00:00:92:00:10 02:00:00:93:00:10
assert_client_networks client-b \
  02:00:00:91:00:11 02:00:00:92:00:11 02:00:00:93:00:11

vm shell admin-dhcp -- sh -ceu '
  grep -Fiq "02:00:00:91:00:10" /var/lib/misc/dnsmasq.leases
  grep -Fiq "02:00:00:91:00:11" /var/lib/misc/dnsmasq.leases
'
vm shell fabric-dhcp -- sh -ceu '
  grep -Fiq "02:00:00:92:00:10" /var/lib/misc/dnsmasq.leases
  grep -Fiq "02:00:00:92:00:11" /var/lib/misc/dnsmasq.leases
'

if vm network link list | awk 'NR > 1 {print $1}' | grep -Fxq private; then
  printf 'private network unexpectedly has a managed link\n' >&2
  exit 1
fi

printf 'stack-network-link carried DHCP for multiple guest MACs over both links and kept the private network isolated.\n'

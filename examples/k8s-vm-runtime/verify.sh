#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

KUBECTL_BIN=${KUBECTL_BIN:-/snap/microk8s/current/kubectl}
KUBECONFIG=${KUBECONFIG:-/var/snap/microk8s/current/credentials/client.config}

kube() {
  if [[ ${KUBE_SUDO:-} == 1 ]]; then
    sudo "$KUBECTL_BIN" --kubeconfig "$KUBECONFIG" "$@"
  else
    "$KUBECTL_BIN" --kubeconfig "$KUBECONFIG" "$@"
  fi
}

ready_pod() {
  local application=$1 pod
  pod=$(kube get pods -n vm-system -l "app=$application" \
    --field-selector=status.phase=Running \
    --sort-by=.metadata.creationTimestamp \
    -o name | tail -n 1)
  pod=${pod#pod/}
  [[ -n "$pod" ]] || {
    printf 'no running %s pod was found\n' "$application" >&2
    return 1
  }
  printf '%s\n' "$pod"
}

runtime_pod=$(ready_pod vmctl)
nico_pod=$(ready_pod nico-services)

vmctl() {
  kube exec -n vm-system "$runtime_pod" -c runtime -- \
    /usr/local/bin/vm-as-owner vm --state-dir /var/lib/vm "$@"
}

link_field() {
  local label=$1 network=$2
  vmctl network link inspect "$network" \
    | awk -v label="$label" \
        'index($0, label) == 1 {sub("^" label "[[:space:]]+", ""); print; exit}'
}

assert_client_networks() {
  local machine=$1 admin_mac=$2 fabric_mac=$3 private_mac=$4
  vmctl shell "$machine" -- sh -ceu '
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

fdb_port() {
  local bridge=$1 mac=$2
  sudo bridge fdb show br "$bridge" \
    | awk -v mac="$mac" '
        tolower($1) == tolower(mac) {
          for (field = 1; field < NF; field++) {
            if ($field == "dev") {
              print $(field + 1)
              exit
            }
          }
        }
      '
}

kube exec -n vm-system "$runtime_pod" -c runtime -- sh -ceu '
  ip link show dev eth0 >/dev/null
  ip link show dev admin-uplink >/dev/null
  ip link show dev fabric-uplink >/dev/null
  [ "$(ip route show default | awk "NR == 1 {print \$5}")" = eth0 ]
'

stack_file=/home/vm/examples/k8s-vm-runtime/vm.yaml
vmctl stack ps -f "$stack_file"
for network in bmc-admin fabric; do
  [[ $(link_field RUNTIME "$network") == ready ]]
done
[[ $(link_field 'EXTERNAL INTERFACE' bmc-admin) == admin-uplink ]]
[[ $(link_field 'EXTERNAL INTERFACE' fabric) == fabric-uplink ]]

admin_id=$(link_field ID bmc-admin)
fabric_id=$(link_field ID fabric)
vmctl stack up -f "$stack_file"
[[ $(link_field ID bmc-admin) == "$admin_id" ]]
[[ $(link_field ID fabric) == "$fabric_id" ]]

assert_client_networks client-a \
  02:00:00:91:00:10 02:00:00:92:00:10 02:00:00:93:00:10
assert_client_networks client-b \
  02:00:00:91:00:11 02:00:00:92:00:11 02:00:00:93:00:11

kube exec -n vm-system "$nico_pod" -- sh -ceu '
  grep -Fiq "02:00:00:91:00:10" /run/admin.leases
  grep -Fiq "02:00:00:91:00:11" /run/admin.leases
  grep -Fiq "02:00:00:92:00:10" /run/fabric.leases
  grep -Fiq "02:00:00:92:00:11" /run/fabric.leases
'

if vmctl network link list | awk 'NR > 1 {print $1}' | grep -Fxq private; then
  printf 'private network unexpectedly has a managed link\n' >&2
  exit 1
fi

admin_port_a=$(fdb_port nico-vm-admin 02:00:00:91:00:10)
admin_port_b=$(fdb_port nico-vm-admin 02:00:00:91:00:11)
fabric_port_a=$(fdb_port nico-vm-fabric 02:00:00:92:00:10)
fabric_port_b=$(fdb_port nico-vm-fabric 02:00:00:92:00:11)
[[ -n "$admin_port_a" && "$admin_port_a" == "$admin_port_b" ]]
[[ -n "$fabric_port_a" && "$fabric_port_a" == "$fabric_port_b" ]]

printf 'two guest MACs reached DHCP over each Multus transit and private L2 stayed isolated\n'

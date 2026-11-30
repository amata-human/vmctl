#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
readonly VM_BINARY="${VM_INTEGRATION_VM_BINARY:-/usr/local/bin/vm}"

sudo_vm() {
  sudo "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

field() {
  local label=$1
  awk -v label="$label" '$1 == label {print $2}'
}

first=$(sudo_vm network export fabric)
host_interface=$(awk '$1 == "HOST" && $2 == "INTERFACE" {print $3}' <<<"$first")
network_interface=$(awk '$1 == "VM" && $2 == "INTERFACE" {print $3}' <<<"$first")
if [[ -z "$host_interface" || -z "$network_interface" ]]; then
  printf 'network-export: could not parse interface identities:\n%s\n' "$first" >&2
  exit 1
fi

sudo ip -o link show dev "$host_interface" | grep -Fq 'mtu 1400'
inspect=$(sudo_vm network inspect fabric)
[[ "$(field STATE <<<"$inspect")" == visible ]]
[[ "$(field RUNTIME <<<"$inspect")" == present ]]

second=$(sudo_vm network export fabric)
[[ "$(awk '$1 == "HOST" && $2 == "INTERFACE" {print $3}' <<<"$second")" == "$host_interface" ]]
[[ "$(awk '$1 == "VM" && $2 == "INTERFACE" {print $3}' <<<"$second")" == "$network_interface" ]]

sudo_vm network unexport fabric >/dev/null
if sudo ip link show dev "$host_interface" >/dev/null 2>&1; then
  printf 'network-export: unexport retained host interface %s\n' "$host_interface" >&2
  exit 1
fi

sudo ip link add name "$network_interface" type dummy
cleanup_conflict() {
  sudo ip link delete "$network_interface" >/dev/null 2>&1 || true
}
trap cleanup_conflict EXIT
if failure=$(sudo_vm network export fabric 2>&1); then
  printf 'network-export: export unexpectedly ignored conflicting peer %s\n' "$network_interface" >&2
  exit 1
fi
if [[ "$failure" != *"network export failed"* || "$failure" != *"publish host veth"* ]]; then
  printf 'network-export: iproute2 failure was not surfaced by the CLI:\n%s\n' "$failure" >&2
  exit 1
fi

inspect=$(sudo_vm network inspect fabric)
[[ "$(field STATE <<<"$inspect")" == hidden ]]
[[ "$(field RUNTIME <<<"$inspect")" == absent ]]
cleanup_conflict
trap - EXIT

recovered=$(sudo_vm network export fabric)
[[ "$(awk '$1 == "HOST" && $2 == "INTERFACE" {print $3}' <<<"$recovered")" == "$host_interface" ]]
[[ "$(awk '$1 == "VM" && $2 == "INTERFACE" {print $3}' <<<"$recovered")" == "$network_interface" ]]
sudo ip -o link show dev "$host_interface" | grep -Fq 'mtu 1400'

sudo_vm network unexport fabric >/dev/null
inspect=$(sudo_vm network inspect fabric)
[[ "$(field STATE <<<"$inspect")" == hidden ]]
[[ "$(field RUNTIME <<<"$inspect")" == absent ]]

printf 'network-export surfaced a real iproute2 failure, recovered, and retained stable interface identity.\n'

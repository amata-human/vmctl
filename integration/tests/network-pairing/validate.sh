#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly VM_BINARY="${VM_INTEGRATION_VM_BINARY:-/usr/local/bin/vm}"
readonly SITE_A_STATE="$VM_INTEGRATION_STATE_DIR/site-a"
readonly SITE_B_STATE="$VM_INTEGRATION_STATE_DIR/site-b"
readonly DEBUG_DIR="$VM_INTEGRATION_STATE_DIR/debug"

sudo -n install -d -o root -g root -m 0700 "$DEBUG_DIR"

vm_a() {
  "$VM_BINARY" --state-dir "$SITE_A_STATE" "$@"
}

vm_b() {
  "$VM_BINARY" --state-dir "$SITE_B_STATE" "$@"
}

sudo_vm_a() {
  sudo -n env VM_SUBCOMMAND_DEBUG_DIR="$DEBUG_DIR" \
    "$VM_BINARY" --state-dir "$SITE_A_STATE" "$@"
}

sudo_vm_b() {
  sudo -n env VM_SUBCOMMAND_DEBUG_DIR="$DEBUG_DIR" \
    "$VM_BINARY" --state-dir "$SITE_B_STATE" "$@"
}

reconcile_pair() {
  local side=$1
  if "sudo_vm_$side" network pair reconcile fabric; then
    return
  fi
  printf 'network-pairing: managed subprocess debug artifacts follow\n' >&2
  sudo -n find "$DEBUG_DIR" -maxdepth 1 -type f -print \
    -exec sed -n '1,240p' {} \; >&2
  return 1
}

expect_unreachable() {
  local machine=$1 target=$2
  if vm_b shell "$machine" -- ping -n -c 1 -W 1 "$target" \
      >/dev/null 2>&1; then
    printf '%s unexpectedly reached %s before its network was paired\n' \
      "$machine" "$target" >&2
    return 1
  fi
  printf 'network-pairing: %s cannot reach %s\n' "$machine" "$target"
}

wait_for_ping() {
  local side=$1 machine=$2 target=$3
  local -a command
  if [[ "$side" == a ]]; then
    command=(vm_a)
  else
    command=(vm_b)
  fi
  for _ in $(seq 1 60); do
    if "${command[@]}" shell "$machine" -- ping -n -c 1 -W 1 "$target" \
        >/dev/null 2>&1; then
      printf 'network-pairing: %s reached %s\n' "$machine" "$target"
      return
    fi
    sleep 1
  done
  printf '%s did not reach %s through the paired fabric\n' \
    "$machine" "$target" >&2
  return 1
}

vm_a stack ps -f "$TEST_DIR/vm.yaml"
vm_b stack ps -f "$TEST_DIR/peer.yaml"

expect_unreachable site-b-node 10.88.0.1

underlay_address=$(ip -4 route get 1.1.1.1 \
  | awk '{for (field = 1; field <= NF; field++) if ($field == "src") {print $(field + 1); exit}}')
if [[ -z "$underlay_address" ]]; then
  printf 'could not determine the L1 underlay address\n' >&2
  exit 1
fi

offer=$(vm_a network pair offer --quiet \
  --advertise "$underlay_address:51820" --listen-port 51820 fabric)
printf 'network-pairing: offer created\n'
response=$(vm_b network pair accept --quiet --yes \
  --advertise "$underlay_address:51821" --listen-port 51821 \
  --persistent-keepalive 1s fabric "$offer")
printf 'network-pairing: offer accepted\n'
vm_a network pair complete --yes fabric "$response"

reconcile_pair a
reconcile_pair b

wait_for_ping b site-b-node 10.88.0.1
wait_for_ping a site-a-node 10.88.0.2
expect_unreachable isolated-node 10.88.0.1

site_a_status=$(sudo_vm_a network pair inspect fabric)
site_b_status=$(sudo_vm_b network pair inspect fabric)
grep -Fq '"runtime": "ready"' <<<"$site_a_status"
grep -Fq '"runtime": "ready"' <<<"$site_b_status"
grep -Fq '"latest_handshake":' <<<"$site_a_status"
grep -Fq '"latest_handshake":' <<<"$site_b_status"

printf 'network-pairing carried guest traffic over WireGuard/VXLAN and kept the unpaired network isolated.\n'

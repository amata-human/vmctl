#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
: "${VM_INTEGRATION_VM_BINARY:?VM_INTEGRATION_VM_BINARY is required}"
readonly VM_BINARY="$VM_INTEGRATION_VM_BINARY"
readonly NESTED_STATE="/home/vm/integration/.state/network-pairing-multihost"
readonly DEBUG_DIR="$NESTED_STATE/debug"

outer_vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

nested_vm() {
  local machine=$1
  shift
  outer_vm shell "$machine" -- /usr/local/bin/vm \
    --state-dir "$NESTED_STATE" "$@"
}

sudo_nested_vm() {
  local machine=$1
  shift
  outer_vm shell "$machine" -- sudo -n \
    env VM_SUBCOMMAND_DEBUG_DIR="$DEBUG_DIR" \
    /usr/local/bin/vm --state-dir "$NESTED_STATE" "$@"
}

reconcile_pair() {
  local machine=$1
  if sudo_nested_vm "$machine" network pair reconcile fabric; then
    return
  fi
  printf 'network-pairing-multihost: %s debug artifacts follow\n' \
    "$machine" >&2
  outer_vm shell "$machine" -- sudo -n find "$DEBUG_DIR" \
    -maxdepth 1 -type f -print -exec sed -n '1,240p' {} \; >&2
  return 1
}

expect_unreachable() {
  local machine=$1 guest=$2 target=$3
  if nested_vm "$machine" shell "$guest" -- \
      ping -n -c 1 -W 1 "$target" >/dev/null 2>&1; then
    printf '%s/%s unexpectedly reached %s\n' \
      "$machine" "$guest" "$target" >&2
    return 1
  fi
  printf 'network-pairing-multihost: %s/%s cannot reach %s\n' \
    "$machine" "$guest" "$target"
}

wait_for_ping() {
  local machine=$1 guest=$2 target=$3
  for _ in $(seq 1 60); do
    if nested_vm "$machine" shell "$guest" -- \
        ping -n -c 1 -W 1 "$target" >/dev/null 2>&1; then
      printf 'network-pairing-multihost: %s/%s reached %s\n' \
        "$machine" "$guest" "$target"
      return
    fi
    sleep 1
  done
  printf '%s/%s did not reach %s through the paired fabric\n' \
    "$machine" "$guest" "$target" >&2
  return 1
}

mapfile -t machine_ids < <(
  for machine in site-a site-b site-c; do
    outer_vm shell "$machine" -- cat /etc/machine-id
  done
)
if [[ "${#machine_ids[@]}" != 3 ]] \
    || [[ "${machine_ids[0]}" == "${machine_ids[1]}" ]] \
    || [[ "${machine_ids[0]}" == "${machine_ids[2]}" ]] \
    || [[ "${machine_ids[1]}" == "${machine_ids[2]}" ]]; then
  printf 'site A, B, and C are not three distinct L1 hosts\n' >&2
  exit 1
fi

for machine in site-a site-b site-c; do
  outer_vm shell "$machine" -- sudo -n install -d \
    -o root -g root -m 0700 "$DEBUG_DIR"
done

expect_unreachable site-a node-a 10.94.0.2
expect_unreachable site-b node-b 10.94.0.1
expect_unreachable site-c node-c 10.94.0.1
expect_unreachable site-c node-c 10.94.0.2

offer=$(nested_vm site-a network pair offer --quiet \
  --advertise 10.93.0.10:51820 --listen-port 51820 fabric)
printf 'network-pairing-multihost: site A offer created\n'
response=$(nested_vm site-b network pair accept --quiet --yes \
  --advertise 10.93.0.20:51820 --listen-port 51820 \
  --persistent-keepalive 1s fabric "$offer")
printf 'network-pairing-multihost: site B accepted the offer\n'
nested_vm site-a network pair complete --yes fabric "$response"

reconcile_pair site-a
reconcile_pair site-b

wait_for_ping site-b node-b 10.94.0.1
wait_for_ping site-a node-a 10.94.0.2
expect_unreachable site-c node-c 10.94.0.1
expect_unreachable site-c node-c 10.94.0.2

site_a_status=$(sudo_nested_vm site-a network pair inspect fabric)
site_b_status=$(sudo_nested_vm site-b network pair inspect fabric)
grep -Fq '"runtime": "ready"' <<<"$site_a_status"
grep -Fq '"runtime": "ready"' <<<"$site_b_status"
grep -Fq '"latest_handshake":' <<<"$site_a_status"
grep -Fq '"latest_handshake":' <<<"$site_b_status"

printf '%s\n' \
  'network-pairing-multihost: A and B exchanged L2 traffic while C remained isolated.'

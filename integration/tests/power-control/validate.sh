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

virsh_request() {
  local machine=$1 command=$2
  vm shell "$machine" -- /usr/local/bin/vm-bmc-virsh \
    --connect vm:///system "$command" power-target
}

expect_response() {
  local stage=$1 actual=$2 expected=$3
  if [[ "$actual" != "$expected" ]]; then
    printf '%s returned %q; expected %q\n' \
      "$stage" "$actual" "$expected" >&2
    return 1
  fi
  printf 'power-control: %s passed\n' "$stage"
}

wait_for_new_boot() {
  local previous=$1 current
  for _ in $(seq 1 120); do
    if current=$(vm shell target -- cat /proc/sys/kernel/random/boot_id 2>/dev/null) \
        && [[ -n "$current" && "$current" != "$previous" ]]; then
      printf '%s\n' "$current"
      return
    fi
    sleep 1
  done
  printf 'target did not return with a new boot ID\n' >&2
  return 1
}

vm stack ps -f "$TEST_DIR/vm.yaml"

state=$(virsh_request bmc domstate)
expect_response 'authorized state query' "$state" 'running'

if rejected=$(virsh_request intruder domstate 2>&1); then
  printf 'unauthorized virsh-compatible state query unexpectedly succeeded\n' >&2
  exit 1
fi
if [[ "$rejected" != *"BMC peer is not authorized to control a machine"* ]]; then
  printf 'unauthorized state query returned an unexpected error: %s\n' "$rejected" >&2
  exit 1
fi
printf 'power-control: unauthorized state query passed\n'

initial_boot=$(vm shell target -- cat /proc/sys/kernel/random/boot_id)
restarted=$(virsh_request bmc reset)
expect_response 'forced restart' "$restarted" ''
restart_boot=$(wait_for_new_boot "$initial_boot")
printf 'power-control: forced restart changed the guest boot ID\n'

powered_off=$(virsh_request bmc destroy)
expect_response 'forced power off' "$powered_off" ''
off_state=$(virsh_request bmc domstate)
expect_response 'powered-off state query' "$off_state" 'shut off'
target_status=$(vm inspect target)
if ! grep -Fq '"state": "stopped"' <<<"$target_status"; then
  printf 'forced power off left an unexpected target record:\n%s\n' \
    "$target_status" >&2
  exit 1
fi

powered_on=$(virsh_request bmc start)
expect_response 'power on' "$powered_on" ''
power_on_boot=$(wait_for_new_boot "$restart_boot")
printf 'power-control: power on returned with a new guest boot ID\n'
on_state=$(virsh_request bmc domstate)
expect_response 'powered-on state query' "$on_state" 'running'

printf 'power-control authorized one virsh-compatible BMC, rejected an intruder, and verified restart, off, and on.\n'

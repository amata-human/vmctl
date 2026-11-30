#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_LIBRARY_TEST_VM_BINARY:?VM_LIBRARY_TEST_VM_BINARY is required}"
: "${VM_LIBRARY_TEST_STATE_DIR:?VM_LIBRARY_TEST_STATE_DIR is required}"
: "${VM_LIBRARY_TEST_STACK:?VM_LIBRARY_TEST_STACK is required}"
: "${VM_LIBRARY_TEST_HELPERS:?VM_LIBRARY_TEST_HELPERS is required}"
readonly SYSTEM_URL='https://127.0.0.1/redfish/v1/Systems/1'
readonly RESET_URL="$SYSTEM_URL/Actions/ComputerSystem.Reset"

# shellcheck source=/dev/null
. "$VM_LIBRARY_TEST_HELPERS"

vm() {
  "$VM_LIBRARY_TEST_VM_BINARY" --state-dir "$VM_LIBRARY_TEST_STATE_DIR" "$@"
}

wait_for_new_boot() {
  local previous=$1 current
  local timeout_seconds=300 deadline probe_timeout sleep_seconds
  deadline=$((SECONDS + timeout_seconds))
  while (( SECONDS < deadline )); do
    probe_timeout=$((deadline - SECONDS))
    if (( probe_timeout > 10 )); then
      probe_timeout=10
    fi
    if current=$(library_test_vm_with_timeout "$probe_timeout" \
        shell target -- cat /proc/sys/kernel/random/boot_id 2>/dev/null) \
        && [[ -n "$current" && "$current" != "$previous" ]]; then
      return
    fi
    if (( SECONDS < deadline )); then
      sleep_seconds=$((deadline - SECONDS))
      if (( sleep_seconds > 1 )); then
        sleep_seconds=1
      fi
      sleep "$sleep_seconds"
    fi
  done
  printf 'Target did not obtain a new boot ID after the Redfish ForceRestart.\n' >&2
  printf '  timeout seconds: %s\n' "$timeout_seconds" >&2
  return 1
}

validate_redfish_power_state() {
  local system status

  if system=$(vm shell bmc -- curl --fail --silent --show-error --insecure \
      --user root:redfish "$SYSTEM_URL"); then
    :
  else
    status=$?
    return "$status"
  fi
  if [[ "$system" != *'"PowerState":"On"'* ]]; then
    printf 'Redfish reported an unexpected target state: %s\n' "$system" >&2
    return 1
  fi
}

initial_boot=
capture_initial_boot() {
  local status

  if initial_boot=$(vm shell target -- cat /proc/sys/kernel/random/boot_id); then
    :
  else
    status=$?
    return "$status"
  fi
  if [[ -z "$initial_boot" ]]; then
    printf 'Target returned an empty initial boot ID.\n' >&2
    return 1
  fi
}

request_force_restart() {
  local response_status status

  if response_status=$(vm shell bmc -- curl --silent --show-error --insecure \
      --output /dev/null --write-out '%{http_code}' \
      --user root:redfish \
      --header 'Content-Type: application/json' \
      --request POST \
      --data '{"ResetType":"ForceRestart"}' \
      "$RESET_URL"); then
    :
  else
    status=$?
    return "$status"
  fi
  if [[ "$response_status" != 204 ]]; then
    printf 'Redfish ForceRestart returned HTTP %s; expected 204\n' \
      "$response_status" >&2
    return 1
  fi
}

restart_operation_id=
capture_pending_restart_operation() {
  local operation

  operation=$(vm shell bmc -- /usr/local/libexec/vm-bmc-virsh \
    --connect vm:///system power-query power-target) || return
  restart_operation_id=$(printf '%s\n' "$operation" \
    | sed -n 's/.*"operation":{"id":"\([^"]*\)".*/\1/p')
  if [[ -z "$restart_operation_id" ]]; then
    printf 'Power query returned no restart operation ID: %s\n' "$operation" >&2
    return 1
  fi
  for expected in \
    '"version":2' \
    '"source_bmc_machine_id":"[^"]\+"' \
    '"target_machine_id":"[^"]\+"' \
    '"action":"ForceRestart"'; do
    if ! printf '%s\n' "$operation" | grep -q "$expected"; then
      printf 'Pending power operation is missing %s: %s\n' "$expected" "$operation" >&2
      return 1
    fi
  done
  if [[ "$operation" != *'"power_state":"on"'* \
      && "$operation" != *'"power_state":"off"'* ]]; then
    printf 'Pending power operation did not report the actual target state: %s\n' \
      "$operation" >&2
    return 1
  fi
  if [[ "$operation" != *'"status":"accepted"'* \
      && "$operation" != *'"status":"running"'* ]]; then
    printf 'ForceRestart was not reported as pending: %s\n' "$operation" >&2
    return 1
  fi
}

validate_completed_restart_operation() {
  local operation

  operation=$(vm shell bmc -- /usr/local/libexec/vm-bmc-virsh \
    --connect vm:///system power-query power-target "$restart_operation_id") || return
  for expected in \
    '"version":2' \
    "\"id\":\"$restart_operation_id\"" \
    '"source_bmc_machine_id":"[^"]\+"' \
    '"target_machine_id":"[^"]\+"' \
    '"action":"ForceRestart"' \
    '"status":"succeeded"' \
    '"power_state":"on"'; do
    if ! printf '%s\n' "$operation" | grep -q "$expected"; then
      printf 'Completed power operation is missing %s: %s\n' "$expected" "$operation" >&2
      return 1
    fi
  done
}

library_test_task 'validate BMC image layers' \
  validate_library_image_layers library/bmc-amd64:latest 2 'BMC image'
library_test_task 'report BMC test stack status' \
  vm stack ps -f "$VM_LIBRARY_TEST_STACK"
library_test_task 'wait for BMC Redfish service' \
  wait_for_guest_service bmc vm-bmc-mock.service
library_test_task 'validate Redfish power state' validate_redfish_power_state
library_test_task 'capture target boot ID' capture_initial_boot
library_test_task 'request Redfish ForceRestart' request_force_restart
if [[ "${VM_LIBRARY_TEST_POWER_OPERATION_QUERY:-}" == 1 ]]; then
  library_test_task 'query pending Redfish ForceRestart' capture_pending_restart_operation
fi
library_test_task 'wait for target reboot' wait_for_new_boot "$initial_boot"
if [[ "${VM_LIBRARY_TEST_POWER_OPERATION_QUERY:-}" == 1 ]]; then
  library_test_task 'query completed Redfish ForceRestart' validate_completed_restart_operation
fi
printf 'bmc-redfish-power: authenticated Redfish ForceRestart rebooted the paired target VM.\n'

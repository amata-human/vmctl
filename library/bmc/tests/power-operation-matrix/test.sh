#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_LIBRARY_TEST_VM_BINARY:?VM_LIBRARY_TEST_VM_BINARY is required}"
: "${VM_LIBRARY_TEST_STATE_DIR:?VM_LIBRARY_TEST_STATE_DIR is required}"
: "${VM_LIBRARY_TEST_STACK:?VM_LIBRARY_TEST_STACK is required}"
: "${VM_LIBRARY_TEST_HELPERS:?VM_LIBRARY_TEST_HELPERS is required}"
: "${VM_LIBRARY_TEST_KEY:?VM_LIBRARY_TEST_KEY is required}"

readonly SYSTEM_URL='https://127.0.0.1/redfish/v1/Systems/1'
readonly RESET_URL="$SYSTEM_URL/Actions/ComputerSystem.Reset"
readonly OPERATION_TIMEOUT_SECONDS=660

# shellcheck source=/dev/null
. "$VM_LIBRARY_TEST_HELPERS"

vm() {
  "$VM_LIBRARY_TEST_VM_BINARY" --state-dir "$VM_LIBRARY_TEST_STATE_DIR" "$@"
}

fail() {
  printf '%s\n' "$1" >&2
  return 1
}

require_contains() {
  local value=$1 expected=$2 label=$3
  [[ "$value" == *"$expected"* ]] \
    || fail "$label is missing $expected: $value"
}

json_string() {
  local key=$1 value=$2
  printf '%s\n' "$value" \
    | sed -n "s/.*\"$key\":\"\([^\"]*\)\".*/\1/p"
}

operation_id() {
  json_string id "$1"
}

operation_status() {
  json_string status "$1"
}

boot_id() {
  vm shell "$1" -- cat /proc/sys/kernel/random/boot_id
}

query_current() {
  vm shell "$1" -- /usr/local/libexec/vm-bmc-virsh \
    --connect vm:///system power-query power-target
}

query_exact() {
  vm shell "$1" -- /usr/local/libexec/vm-bmc-virsh \
    --connect vm:///system power-query power-target "$2"
}

boot_selection() {
  vm shell "$1" -- /usr/local/libexec/vm-bmc-virsh \
    --connect vm:///system boot-selection power-target
}

request_action() {
  local bmc=$1 action=$2 response_status
  response_status=$(vm shell "$bmc" -- curl --silent --show-error --insecure \
    --output /dev/null --write-out '%{http_code}' \
    --user root:redfish --header 'Content-Type: application/json' \
    --request POST --data "{\"ResetType\":\"$action\"}" "$RESET_URL") || return
  [[ "$response_status" == 204 ]] \
    || fail "Redfish $action returned HTTP $response_status; expected 204"
}

request_action_returns_pending() {
  local bmc=$1 action=$2 started=$SECONDS
  request_action "$bmc" "$action" || return
  (( SECONDS - started < 5 )) \
    || fail "Redfish $action waited for the physical transition instead of returning pending"
}

wait_for_new_boot() {
  local target=$1 previous=$2 current deadline
  deadline=$((SECONDS + OPERATION_TIMEOUT_SECONDS))
  while (( SECONDS < deadline )); do
    if current=$(library_test_vm_with_timeout 10 shell "$target" -- \
        cat /proc/sys/kernel/random/boot_id 2>/dev/null) \
        && [[ -n "$current" && "$current" != "$previous" ]]; then
      return
    fi
    sleep 1
  done
  fail "$target did not obtain a new boot ID within $OPERATION_TIMEOUT_SECONDS seconds"
}

wait_for_power_state() {
  local bmc=$1 expected=$2 system deadline
  deadline=$((SECONDS + OPERATION_TIMEOUT_SECONDS))
  while (( SECONDS < deadline )); do
    if system=$(vm shell "$bmc" -- curl --fail --silent --show-error --insecure \
        --user root:redfish "$SYSTEM_URL" 2>/dev/null) \
        && [[ "$system" == *"\"PowerState\":\"$expected\""* ]]; then
      return
    fi
    sleep 1
  done
  fail "$bmc did not report Redfish power state $expected within $OPERATION_TIMEOUT_SECONDS seconds"
}

wait_for_operation_status() {
  local bmc=$1 id=$2 expected=$3 operation status deadline
  deadline=$((SECONDS + OPERATION_TIMEOUT_SECONDS))
  while (( SECONDS < deadline )); do
    if operation=$(query_exact "$bmc" "$id" 2>/dev/null); then
      status=$(operation_status "$operation")
      if [[ "$status" == "$expected" ]]; then
        printf '%s\n' "$operation"
        return
      fi
      case "$status" in
        failed|canceled|superseded)
          fail "operation $id became $status while waiting for $expected: $operation"
          ;;
      esac
    fi
    sleep 1
  done
  fail "operation $id did not become $expected within $OPERATION_TIMEOUT_SECONDS seconds"
}

capture_pending_operation() {
  local bmc=$1 expected_action=$2 operation id status
  operation=$(query_current "$bmc") || return
  id=$(operation_id "$operation")
  status=$(operation_status "$operation")
  [[ -n "$id" ]] || { fail "power query returned no operation ID: $operation"; return; }
  [[ "$status" == accepted || "$status" == running ]] \
    || { fail "operation $id is not pending: $operation"; return; }
  require_contains "$operation" "\"action\":\"$expected_action\"" \
    "pending operation" || return
  printf '%s\n' "$id"
}

capture_current_operation() {
  local bmc=$1 expected_action=$2 operation id
  operation=$(query_current "$bmc") || return
  id=$(operation_id "$operation")
  [[ -n "$id" ]] || { fail "power query returned no operation ID: $operation"; return; }
  require_contains "$operation" "\"action\":\"$expected_action\"" \
    "current operation" || return
  printf '%s\n' "$id"
}

disable_guest_poweroff() {
  vm shell "$1" -- sudo systemctl mask --runtime systemd-logind.service >/dev/null || return
  vm shell "$1" -- sudo systemctl stop systemd-logind.service >/dev/null
}

prepare_graceful_timeout() {
  disable_guest_poweroff target-a || return
  request_action_returns_pending bmc-a GracefulRestart || return
  capture_pending_operation bmc-a GracefulRestart
}

assert_succeeded_on() {
  local bmc=$1 id=$2 operation
  operation=$(wait_for_operation_status "$bmc" "$id" succeeded) || return
  require_contains "$operation" '"power_state":"on"' "succeeded operation"
}

recover_target_a_with_force_restart() {
  recover_target_with_force_restart target-a bmc-a
}

recover_target_with_force_restart() {
  local target=$1 bmc=$2
  local previous=${3:-} id
  if [[ -z "$previous" ]]; then
    previous=$(boot_id "$target") || return
  fi
  request_action_returns_pending "$bmc" ForceRestart || return
  id=$(capture_pending_operation "$bmc" ForceRestart) || return
  wait_for_new_boot "$target" "$previous" || return
  assert_succeeded_on "$bmc" "$id"
}

test_graceful_success() {
  local previous id
  previous=$(boot_id target-a) || return
  request_action_returns_pending bmc-a GracefulRestart || return
  id=$(capture_pending_operation bmc-a GracefulRestart) || return
  wait_for_new_boot target-a "$previous" || return
  assert_succeeded_on bmc-a "$id"
}

test_graceful_timeout() {
  local id operation
  id=$(prepare_graceful_timeout) || return
  operation=$(wait_for_operation_status bmc-a "$id" failed) || return
  require_contains "$operation" '"code":"graceful_shutdown_timeout"' "failed operation" || return
  require_contains "$operation" '"recommended_action":"ForceRestart"' "failed operation" || return
  require_contains "$operation" '"power_state":"on"' "failed operation" || return
  recover_target_a_with_force_restart
}

test_force_after_failure() {
  local failed_id failed force_id previous operation
  failed_id=$(prepare_graceful_timeout) || return
  failed=$(wait_for_operation_status bmc-a "$failed_id" failed) || return
  require_contains "$failed" '"recommended_action":"ForceRestart"' "failed operation" || return
  previous=$(boot_id target-a) || return
  request_action_returns_pending bmc-a ForceRestart || return
  force_id=$(capture_pending_operation bmc-a ForceRestart) || return
  [[ "$force_id" != "$failed_id" ]] \
    || { fail "ForceRestart reused the failed operation ID"; return; }
  operation=$(query_exact bmc-a "$force_id") || return
  require_contains "$operation" "\"retry_of_operation_id\":\"$failed_id\"" \
    "ForceRestart operation" || return
  wait_for_new_boot target-a "$previous" || return
  assert_succeeded_on bmc-a "$force_id"
}

test_unrelated_isolation() {
  local previous graceful_previous first_id second_id
  local graceful_target=target-a graceful_bmc=bmc-a forced_target=target-b forced_bmc=bmc-b
  first_id=$(vm inspect target-a | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])') || return
  second_id=$(vm inspect target-b | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])') || return
  # Make the stuck target sort first so a preempted serial dispatcher cannot
  # accidentally serve the other target first. Do not assume UUID allocation
  # follows the order in which the machines were created.
  if [[ "$second_id" < "$first_id" ]]; then
    graceful_target=target-b graceful_bmc=bmc-b forced_target=target-a forced_bmc=bmc-a
  fi
  printf 'Isolation ordering: %s is the first queued target; %s must progress independently.\n' \
    "$graceful_target" "$forced_target"
  previous=$(boot_id "$forced_target") || return
  graceful_previous=$(boot_id "$graceful_target") || return
  disable_guest_poweroff "$graceful_target" || return
  python3 "$(dirname -- "${BASH_SOURCE[0]}")/isolation.py" "$graceful_bmc" "$forced_bmc" || return
  wait_for_new_boot "$forced_target" "$previous" || return
  recover_target_with_force_restart "$graceful_target" "$graceful_bmc" "$graceful_previous"
}

test_duplicate_coalescing() {
  local previous first_id second_id
  previous=$(boot_id target-a) || return
  request_action_returns_pending bmc-a ForceRestart || return
  first_id=$(capture_pending_operation bmc-a ForceRestart) || return
  request_action_returns_pending bmc-a ForceRestart || return
  second_id=$(capture_pending_operation bmc-a ForceRestart) || return
  [[ "$second_id" == "$first_id" ]] \
    || { fail "duplicate ForceRestart created operations $first_id and $second_id"; return; }
  wait_for_new_boot target-a "$previous" || return
  assert_succeeded_on bmc-a "$first_id"
}

test_force_supersedes_graceful() {
  local previous graceful_id force_id graceful
  disable_guest_poweroff target-a || return
  previous=$(boot_id target-a) || return
  request_action_returns_pending bmc-a GracefulRestart || return
  graceful_id=$(capture_pending_operation bmc-a GracefulRestart) || return
  request_action_returns_pending bmc-a ForceRestart || return
  force_id=$(capture_pending_operation bmc-a ForceRestart) || return
  [[ "$force_id" != "$graceful_id" ]] \
    || { fail "ForceRestart coalesced with weaker GracefulRestart"; return; }
  graceful=$(wait_for_operation_status bmc-a "$graceful_id" superseded) || return
  require_contains "$graceful" "\"superseded_by_operation_id\":\"$force_id\"" \
    "superseded graceful operation" || return
  wait_for_new_boot target-a "$previous" || return
  assert_succeeded_on bmc-a "$force_id"
}

test_forceoff_supersedes_graceful() {
  local graceful_id force_id graceful operation
  disable_guest_poweroff target-a || return
  request_action_returns_pending bmc-a GracefulRestart || return
  graceful_id=$(capture_pending_operation bmc-a GracefulRestart) || return
  request_action_returns_pending bmc-a ForceOff || return
  force_id=$(capture_current_operation bmc-a ForceOff) || return
  graceful=$(wait_for_operation_status bmc-a "$graceful_id" superseded) || return
  require_contains "$graceful" "\"superseded_by_operation_id\":\"$force_id\"" \
    "superseded graceful operation" || return
  wait_for_power_state bmc-a Off || return
  operation=$(wait_for_operation_status bmc-a "$force_id" succeeded) || return
  require_contains "$operation" '"power_state":"off"' "ForceOff operation"
}

test_graceful_coalesces_force() {
  local previous force_id current
  previous=$(boot_id target-a) || return
  request_action_returns_pending bmc-a ForceRestart || return
  force_id=$(capture_pending_operation bmc-a ForceRestart) || return
  request_action_returns_pending bmc-a GracefulRestart || return
  current=$(query_current bmc-a) || return
  require_contains "$current" "\"id\":\"$force_id\"" "coalesced operation" || return
  require_contains "$current" '"action":"ForceRestart"' "coalesced operation" || return
  wait_for_new_boot target-a "$previous" || return
  assert_succeeded_on bmc-a "$force_id"
}

test_concurrent() {
  local previous id
  previous=$(boot_id target-a) || return
  request_action_returns_pending bmc-a ForceRestart &
  local first_pid=$!
  request_action_returns_pending bmc-a ForceRestart &
  local second_pid=$!
  wait "$first_pid" || return
  wait "$second_pid" || return
  id=$(capture_pending_operation bmc-a ForceRestart) || return
  wait_for_new_boot target-a "$previous" || return
  assert_succeeded_on bmc-a "$id"
}

test_daemon_recovery() {
  local id operation
  disable_guest_poweroff target-a || return
  request_action_returns_pending bmc-a GracefulRestart || return
  id=$(capture_pending_operation bmc-a GracefulRestart) || return
  XDG_RUNTIME_DIR="$VM_LIBRARY_TEST_AMBIENT_RUNTIME_DIR" \
    systemctl --user restart vm-daemon.service || return
  XDG_RUNTIME_DIR="$VM_LIBRARY_TEST_AMBIENT_RUNTIME_DIR" \
    systemctl --user is-active --quiet vm-daemon.service || return
  operation=$(query_exact bmc-a "$id") || return
  require_contains "$operation" "\"id\":\"$id\"" "recovered operation" || return
  operation=$(wait_for_operation_status bmc-a "$id" failed) || return
  require_contains "$operation" '"code":"graceful_shutdown_timeout"' "recovered operation" || return
  recover_target_a_with_force_restart
}

test_client_disconnect() {
  local previous id
  previous=$(boot_id target-a) || return
  if vm shell bmc-a -- curl --silent --show-error --insecure --max-time 0.2 \
      --output /dev/null --user root:redfish \
      --header 'Content-Type: application/json' \
      --header 'X-VM-Test-Disconnect-After-Commit: 1' \
      --request POST --data '{"ResetType":"ForceRestart"}' "$RESET_URL"; then
    fail "disconnect test unexpectedly received the delayed Redfish response"
    return
  fi
  id=$(capture_pending_operation bmc-a ForceRestart) || return
  wait_for_new_boot target-a "$previous" || return
  assert_succeeded_on bmc-a "$id"
}

test_boot_once() {
  local previous id selection operation status
  vm shell bmc-a -- sh -c \
    "printf '%s\\n' '<domain><os><boot dev=\"network\"/><boot dev=\"hd\"/></os></domain>' >/tmp/power-target.xml" || return
  vm shell bmc-a -- /usr/local/libexec/vm-bmc-virsh \
    --connect vm:///system define /tmp/power-target.xml || return
  selection=$(boot_selection bmc-a) || return
  require_contains "$selection" '"pending":{"boot_device":"network"}' "armed boot selection" || return
  previous=$(boot_id target-a) || return
  request_action_returns_pending bmc-a ForceRestart || return
  id=$(capture_pending_operation bmc-a ForceRestart) || return
  selection=$(boot_selection bmc-a) || return
  if [[ "$selection" != *'"reserved":{"boot_device":"network"}'* ]]; then
    operation=$(query_exact bmc-a "$id") || return
    status=$(operation_status "$operation")
    [[ "$status" == succeeded ]] \
      || { fail "boot selection cleared while operation $id was $status: $selection"; return; }
    require_contains "$selection" '"pending":{"boot_device":"disk"}' \
      "selection consumed by succeeded operation" || return
  fi
  wait_for_new_boot target-a "$previous" || return
  assert_succeeded_on bmc-a "$id" || return
  selection=$(boot_selection bmc-a) || return
  require_contains "$selection" '"pending":{"boot_device":"disk"}' "consumed boot selection" || return
  [[ "$selection" != *'"reserved"'* ]] \
    || fail "boot selection remained reserved after successful boot: $selection"
}

test_authorization() {
  local previous id output
  previous=$(boot_id target-a) || return
  request_action_returns_pending bmc-a ForceRestart || return
  id=$(capture_pending_operation bmc-a ForceRestart) || return
  if output=$(query_exact bmc-b "$id" 2>&1); then
    fail "unrelated BMC queried operation $id: $output"
    return
  fi
  [[ "$output" != *target-a* && "$output" != *bmc-a* ]] \
    || { fail "authorization failure disclosed operation ownership: $output"; return; }
  wait_for_new_boot target-a "$previous" || return
  assert_succeeded_on bmc-a "$id"
}

test_history() {
  local previous first_id second_id first
  previous=$(boot_id target-a) || return
  request_action_returns_pending bmc-a ForceRestart || return
  first_id=$(capture_pending_operation bmc-a ForceRestart) || return
  wait_for_new_boot target-a "$previous" || return
  assert_succeeded_on bmc-a "$first_id" || return
  request_action_returns_pending bmc-a ForceOff || return
  second_id=$(capture_current_operation bmc-a ForceOff) || return
  [[ "$second_id" != "$first_id" ]] \
    || { fail "later operation reused historical ID $first_id"; return; }
  wait_for_operation_status bmc-a "$second_id" succeeded >/dev/null || return
  first=$(query_exact bmc-a "$first_id") || return
  require_contains "$first" '"status":"succeeded"' "historical operation" || return
  require_contains "$first" '"action":"ForceRestart"' "historical operation"
}

test_actual_state() {
  local off_id on_id operation
  wait_for_power_state bmc-a On || return
  request_action_returns_pending bmc-a ForceOff || return
  off_id=$(capture_current_operation bmc-a ForceOff) || return
  wait_for_power_state bmc-a Off || return
  operation=$(wait_for_operation_status bmc-a "$off_id" succeeded) || return
  require_contains "$operation" '"power_state":"off"' "completed ForceOff" || return
  request_action_returns_pending bmc-a ForceOff || return
  off_id=$(capture_current_operation bmc-a ForceOff) || return
  operation=$(wait_for_operation_status bmc-a "$off_id" succeeded) || return
  require_contains "$operation" '"power_state":"off"' "repeated ForceOff" || return
  request_action_returns_pending bmc-a On || return
  on_id=$(capture_current_operation bmc-a On) || return
  wait_for_power_state bmc-a On || return
  operation=$(wait_for_operation_status bmc-a "$on_id" succeeded) || return
  require_contains "$operation" '"power_state":"on"' "completed On"
}

library_test_task 'validate BMC image layers' \
  validate_library_image_layers library/bmc-amd64:latest 2 'BMC image'
library_test_task 'report power-operation stack status' \
  vm stack ps -f "$VM_LIBRARY_TEST_STACK"
library_test_task 'wait for first BMC Redfish service' \
  wait_for_guest_service bmc-a vm-bmc-mock.service
library_test_task 'wait for second BMC Redfish service' \
  wait_for_guest_service bmc-b vm-bmc-mock.service

case "$VM_LIBRARY_TEST_KEY" in
  bmc/power-operation-graceful-success)
    library_test_task 'complete a graceful restart operation' test_graceful_success ;;
  bmc/power-operation-graceful-timeout)
    library_test_task 'report a terminal graceful restart timeout' test_graceful_timeout ;;
  bmc/power-operation-force-after-failure)
    library_test_task 'link ForceRestart to the failed graceful operation' test_force_after_failure ;;
  bmc/power-operation-unrelated-isolation)
    library_test_task 'restart an unrelated target during a stuck graceful request' test_unrelated_isolation ;;
  bmc/power-operation-duplicate-coalescing)
    library_test_task 'coalesce duplicate ForceRestart requests' test_duplicate_coalescing ;;
  bmc/power-operation-force-supersedes-graceful)
    library_test_task 'supersede GracefulRestart with ForceRestart' test_force_supersedes_graceful ;;
  bmc/power-operation-forceoff-supersedes-graceful)
    library_test_task 'supersede GracefulRestart with ForceOff' test_forceoff_supersedes_graceful ;;
  bmc/power-operation-graceful-coalesces-force)
    library_test_task 'coalesce GracefulRestart with active ForceRestart' test_graceful_coalesces_force ;;
  bmc/power-operation-concurrent)
    library_test_task 'serialize concurrent same-target requests' test_concurrent ;;
  bmc/power-operation-daemon-recovery)
    library_test_task 'recover an in-flight operation after daemon restart' test_daemon_recovery ;;
  bmc/power-operation-client-disconnect)
    library_test_task 'continue an accepted operation after client disconnect' test_client_disconnect ;;
  bmc/power-operation-boot-once)
    library_test_task 'clear boot-once intent only after successful boot' test_boot_once ;;
  bmc/power-operation-authorization)
    library_test_task 'deny cross-BMC operation queries' test_authorization ;;
  bmc/power-operation-history)
    library_test_task 'retain terminal operation history' test_history ;;
  bmc/power-operation-actual-state)
    library_test_task 'report actual target power with operation status' test_actual_state ;;
  *) fail "unsupported power-operation matrix key: $VM_LIBRARY_TEST_KEY" ;;
esac

printf '%s: power-operation contract passed.\n' "$VM_LIBRARY_TEST_KEY"

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

require_command vm
require_file "$REPOSITORY_DIR/build/bin/vm-bmc-virsh"
require_file "$REPOSITORY_DIR/build/bin/vm-integration-result"
validate_acceptance_selection

VM_BINARY=$(command -v vm)
readonly VM_BINARY
readonly RESULT_BINARY="$REPOSITORY_DIR/build/bin/vm-integration-result"
readonly RUN_ID="${VM_INTEGRATION_RUN_ID:-$(date -u +%Y%m%dT%H%M%SZ)-$$}"
validate_run_id "$RUN_ID"
readonly RUN_ROOT="$INTEGRATION_DIR/.work/$RUN_ID"
readonly STATE_ROOT="$INTEGRATION_DIR/.state/$RUN_ID"
readonly RESULTS_DIR="$RUN_ROOT/results"
readonly CONFIG_ROOT="$RUN_ROOT/config"
readonly VM_VERSION_FILE="$RUN_ROOT/vm-version.json"
readonly SOURCE_REVISION="${VM_INTEGRATION_SOURCE_REVISION:-unknown}"
readonly RUN_STARTED_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
readonly HOST_REFERENCE="${RUNNER_OS:-linux}/${RUNNER_ARCH:-$(uname -m)}"
readonly ACCELERATION="$(host_acceleration)"
readonly DAEMON_MODE="$(acceptance_daemon_mode)"

install -d -m 0700 "$RUN_ROOT" "$STATE_ROOT" "$RESULTS_DIR" "$CONFIG_ROOT"
RUNTIME_ROOT="$(create_vm_runtime_directory)"
readonly RUNTIME_ROOT
export XDG_RUNTIME_DIR="$RUNTIME_ROOT"
export XDG_CONFIG_HOME="$CONFIG_ROOT"

finalize_run() {
  local status=$?
  local result=passed
  trap - EXIT
  if ! stop_vm_daemon; then
    printf 'Failed to stop the L0 VM daemon.\n' >&2
    status=1
  fi
  if ! remove_vm_runtime_directory "$RUNTIME_ROOT"; then
    printf 'Failed to remove L0 VM runtime directory.\n' >&2
    status=1
  fi
  if [[ "$status" != 0 ]]; then
    result=failed
  fi
  if ! "$RESULT_BINARY" summary \
      --output "$RESULTS_DIR/manifest.json" \
      --results-directory "$RESULTS_DIR" \
      --run-id "$RUN_ID" \
      --source-revision "$SOURCE_REVISION" \
      --vm-version-file "$VM_VERSION_FILE" \
      --bases l0-host \
      --tests "${VM_INTEGRATION_TESTS:-$DEFAULT_ACCEPTANCE_TESTS}" \
      --started-at "$RUN_STARTED_AT" \
      --finished-at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
      --result "$result"; then
    printf 'Failed to write L0 acceptance run manifest.\n' >&2
    status=1
  fi
  exit "$status"
}
trap finalize_run EXIT

"$VM_BINARY" version --format json >"$VM_VERSION_FILE"
REQUIRE_KVM="$(acceptance_require_kvm)"
readonly REQUIRE_KVM

mapfile -t tests < <(integration_tests)
if acceptance_should_skip_for_kvm "$REQUIRE_KVM" "$ACCELERATION"; then
  for test in "${tests[@]}"; do
    if [[ "${GITHUB_ACTIONS:-}" == true ]]; then
      printf '::warning title=KVM required::Skipping %s because this runner uses QEMU TCG.\n' \
        "$test"
    else
      printf 'warning: skipping %s because it requires KVM and this host uses QEMU TCG.\n' \
        "$test" >&2
    fi
  done
  exit 0
fi

record_result() {
  local test=$1 started_at=$2 finished_at=$3 result=$4 failed_phase=$5 cleanup_result=$6
  "$RESULT_BINARY" record \
    --output "$RESULTS_DIR/l0-host--${test}.json" \
    --run-id "$RUN_ID" \
    --source-revision "$SOURCE_REVISION" \
    --vm-version-file "$VM_VERSION_FILE" \
    --base l0-host \
    --base-reference "$HOST_REFERENCE" \
    --image-identity not-applicable \
    --test "$test" \
    --topology l0-host \
    --acceleration "$ACCELERATION" \
    --started-at "$started_at" \
    --finished-at "$finished_at" \
    --result "$result" \
    --failed-phase "$failed_phase" \
    --cleanup-result "$cleanup_result"
}

run_test() {
  local test=$1
  local test_dir="$INTEGRATION_DIR/tests/$test"
  local state_dir="$STATE_ROOT/$test"
  local test_status=0 failed_phase="" cleanup_result=passed result=passed
  local started_at ssh_authorized_key
  started_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  install -d -m 0700 "$state_dir"
  ensure_vm_identity "$state_dir"
  ssh_authorized_key=$(tr -d '\n' <"$state_dir/ssh/identity.pub")

  printf 'Running %s directly on the L0 host\n' "$test"
  env VM_INTEGRATION_STATE_DIR="$state_dir" \
    VM_INTEGRATION_VM_BINARY="$VM_BINARY" \
    VM_INTEGRATION_PACKER_LOG="${VM_INTEGRATION_PACKER_LOG:-}" \
    VM_INTEGRATION_SSH_AUTHORIZED_KEY="$ssh_authorized_key" \
    "$test_dir/setup.sh" || { test_status=$?; failed_phase=setup; }
  if [[ "$test_status" == 0 ]]; then
    env VM_INTEGRATION_STATE_DIR="$state_dir" \
      VM_INTEGRATION_VM_BINARY="$VM_BINARY" \
      VM_INTEGRATION_SSH_AUTHORIZED_KEY="$ssh_authorized_key" \
      "$test_dir/validate.sh" || { test_status=$?; failed_phase=validate; }
  fi
  if [[ "$test_status" != 0 && "${VM_INTEGRATION_KEEP_FAILED:-}" == 1 ]]; then
    printf 'Retaining failed %s topology in %s\n' "$test" "$state_dir" >&2
    record_result "$test" "$started_at" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
      failed "$failed_phase" retained
    return "$test_status"
  fi
  env VM_INTEGRATION_STATE_DIR="$state_dir" \
    VM_INTEGRATION_VM_BINARY="$VM_BINARY" \
    VM_INTEGRATION_SSH_AUTHORIZED_KEY="$ssh_authorized_key" \
    "$test_dir/destroy.sh" || {
      cleanup_result=failed
      if [[ "$test_status" == 0 ]]; then
        test_status=1
        failed_phase=destroy
      fi
    }
  if [[ "$test_status" != 0 ]]; then
    result=failed
  fi
  record_result "$test" "$started_at" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    "$result" "$failed_phase" "$cleanup_result"
  return "$test_status"
}

printf 'L0 host acceleration: %s\n' "$ACCELERATION"
start_vm_daemon "$VM_BINARY" "$RUN_ROOT/vm-daemon.log" "$DAEMON_MODE"
for test in "${tests[@]}"; do
  run_test "$test"
done

printf 'L0 functional acceptance run %s passed.\n' "$RUN_ID"

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

require_command vm
require_command vm-integration-result
validate_base_selection
if [[ "${VM_INTEGRATION_USE_LOCAL:-}" != 1 ]]; then
  : "${NVCR_REPOSITORY:?NVCR_REPOSITORY must name the NVCR repository}"
  : "${VM_INTEGRATION_TAG:?VM_INTEGRATION_TAG must be an immutable image tag}"
fi

readonly VM_BINARY="$(command -v vm)"
readonly RESULT_BINARY="$(command -v vm-integration-result)"
readonly RUN_ID="${VM_INTEGRATION_RUN_ID:-$(date -u +%Y%m%dT%H%M%SZ)-$$}"
validate_run_id "$RUN_ID"
readonly RUN_ROOT="$INTEGRATION_DIR/.work/$RUN_ID"
readonly STATE_ROOT="$INTEGRATION_DIR/.state/$RUN_ID"
readonly RESULTS_DIR="$RUN_ROOT/results"
readonly CONFIG_ROOT="$RUN_ROOT/config"
readonly VM_VERSION_FILE="$RUN_ROOT/vm-version.json"
readonly SOURCE_REVISION="${VM_INTEGRATION_SOURCE_REVISION:-unknown}"
readonly RUN_STARTED_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
readonly ACCELERATION="$(host_acceleration)"

"$VM_BINARY" doctor

install -d -m 0700 "$RUN_ROOT" "$STATE_ROOT" "$RESULTS_DIR"
prepare_l1_runtime "$CONFIG_ROOT"

finalize_run() {
  local status=$?
  local result=passed
  trap - EXIT
  if ! stop_vm_daemon; then
    printf 'Failed to stop the L1 compatibility daemon.\n' >&2
    status=1
  fi
  if [[ "$status" != 0 ]] && ! capture_vm_runtime_diagnostics \
      "$RESULTS_DIR/runtime-diagnostics" "$RUN_ROOT/vm-daemon.log" "$L1_RUNTIME_DIR"; then
    printf 'warning: final L1 process logs could not be retained; continuing cleanup\n' >&2
  fi
  if ! remove_vm_runtime_directory "$L1_RUNTIME_DIR"; then
    printf 'Failed to remove the L1 compatibility runtime directory.\n' >&2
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
      --bases "${VM_INTEGRATION_BASES:-$DEFAULT_INTEGRATION_BASES}" \
      --tests host-compatibility \
      --started-at "$RUN_STARTED_AT" \
      --finished-at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
      --result "$result"; then
    printf 'Failed to write L1 compatibility run manifest.\n' >&2
    status=1
  fi
  exit "$status"
}
trap finalize_run EXIT
"$VM_BINARY" version --format json >"$VM_VERSION_FILE"

printf 'L1 host acceleration: %s\n' "$ACCELERATION"

record_result() {
  local base=$1 base_reference=$2 image_identity=$3 started_at=$4
  local finished_at=$5 result=$6 failed_phase=$7 cleanup_result=$8
  "$RESULT_BINARY" record \
    --output "$RESULTS_DIR/${base}--host-compatibility.json" \
    --run-id "$RUN_ID" \
    --source-revision "$SOURCE_REVISION" \
    --vm-version-file "$VM_VERSION_FILE" \
    --base "$base" \
    --base-reference "$base_reference" \
    --image-identity "$image_identity" \
    --test host-compatibility \
    --topology l1-compatibility \
    --acceleration "$ACCELERATION" \
    --started-at "$started_at" \
    --finished-at "$finished_at" \
    --result "$result" \
    --failed-phase "$failed_phase" \
      --cleanup-result "$cleanup_result"
}

capture_l1_diagnostic() {
  local label=$1 output_path=$2
  shift 2
  local status
  if "$@" >"$output_path" 2>&1; then
    return
  else
    status=$?
  fi
  printf 'warning: L1 %s diagnostics failed with status %d; continuing cleanup\n' \
    "$label" "$status" >&2
}

capture_l1_diagnostics() {
  local base=$1 state_dir=$2
  local diagnostics_dir="$RESULTS_DIR/${base}--diagnostics"
  if ! install -d -m 0700 "$diagnostics_dir"; then
    return 1
  fi
  if ! capture_vm_runtime_diagnostics "$diagnostics_dir" "$RUN_ROOT/vm-daemon.log" "$L1_RUNTIME_DIR"; then
    printf 'warning: L1 process logs could not be retained; continuing cleanup\n' >&2
  fi
  capture_l1_diagnostic apparmor "$diagnostics_dir/apparmor.log" \
    sudo -n journalctl -k --since "$RUN_STARTED_AT" --no-pager --grep='apparmor=.*DENIED'
  capture_l1_diagnostic machine "$diagnostics_dir/machine.json" \
    "$VM_BINARY" --state-dir "$state_dir" inspect l1
  capture_l1_diagnostic console "$diagnostics_dir/serial-console.log" \
    "$VM_BINARY" --state-dir "$state_dir" logs l1
  capture_l1_diagnostic network "$diagnostics_dir/networks.txt" \
    "$VM_BINARY" --state-dir "$state_dir" network list
  capture_l1_diagnostic guest "$diagnostics_dir/guest-boot.txt" \
    timeout 30s "$VM_BINARY" --state-dir "$state_dir" shell l1 -- sh -cu '
      sudo cloud-init status --long
      cloud_status=$?
      sudo journalctl --no-pager -b \
        -u cloud-init-local.service \
        -u cloud-init-network.service \
        -u cloud-config.service \
        -u cloud-final.service
      journal_status=$?
      ip -brief address
      address_status=$?
      ip route
      route_status=$?
      test "$cloud_status" -eq 0 \
        && test "$journal_status" -eq 0 \
        && test "$address_status" -eq 0 \
        && test "$route_status" -eq 0
    '
}

run_base() {
  local base=$1
  local base_root="$RUN_ROOT/$base"
  local state_dir="$STATE_ROOT/$base"
  local stack_file="$INTEGRATION_DIR/bases/$base/vm.yaml"
  local local_tag base_reference base_identity
  local started_at
  started_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  local_tag=$(local_l1_tag "$base")
  install -d -m 0700 "$base_root" "$state_dir"
  ensure_vm_identity "$state_dir"
  export VM_INTEGRATION_SSH_AUTHORIZED_KEY
  VM_INTEGRATION_SSH_AUTHORIZED_KEY=$(tr -d '\n' <"$state_dir/ssh/identity.pub")

  if [[ "${VM_INTEGRATION_USE_LOCAL:-}" == 1 ]]; then
    local build_state="$INTEGRATION_DIR/.work/build/state"
    base_reference="local:$local_tag"
    printf 'Importing locally built %s\n' "$local_tag"
    if base_identity=$("$VM_BINARY" --state-dir "$build_state" image export \
        --output - "$local_tag" \
        | "$VM_BINARY" --state-dir "$state_dir" image import \
            --tag "$local_tag" -); then
      :
    else
      local status=$?
      record_result "$base" "$base_reference" unavailable "$started_at" \
        "$(date -u +%Y-%m-%dT%H:%M:%SZ)" failed base-image not-run
      return "$status"
    fi
  else
    base_reference=$(remote_l1_reference "$base")
    printf 'Pulling %s\n' "$base_reference"
    if base_identity=$("$VM_BINARY" --state-dir "$state_dir" image pull \
        --tag "$local_tag" "$base_reference"); then
      :
    else
      local status=$?
      record_result "$base" "$base_reference" unavailable "$started_at" \
        "$(date -u +%Y-%m-%dT%H:%M:%SZ)" failed base-image not-run
      return "$status"
    fi
  fi
  base_identity=${base_identity//$'\n'/}

  local failed_phase="" cleanup_result=passed
  cleanup_l1() {
    local status=$?
    trap - RETURN
    local result=passed cleanup_status=0 record_status=0
    if [[ -n "$failed_phase" && "$status" == 0 ]]; then
      status=1
    fi
    if [[ "$status" != 0 && "${VM_INTEGRATION_KEEP_FAILED:-}" == 1 ]]; then
      printf 'Retaining failed L1 compatibility host %s in %s\n' "$base" "$state_dir" >&2
      record_result "$base" "$base_reference" "$base_identity" "$started_at" \
        "$(date -u +%Y-%m-%dT%H:%M:%SZ)" failed "$failed_phase" retained
      return "$status"
    fi
    if [[ "$status" != 0 ]]; then
      local diagnostic_status
      if capture_l1_diagnostics "$base" "$state_dir"; then
        :
      else
        diagnostic_status=$?
        printf 'warning: L1 diagnostics could not be retained for %s (status %d); continuing cleanup\n' \
          "$base" "$diagnostic_status" >&2
      fi
    fi
    "$VM_BINARY" --state-dir "$state_dir" stack down \
      --force --remove-orphans -f "$stack_file" || cleanup_status=$?
    if [[ "$cleanup_status" != 0 ]]; then
      cleanup_result=failed
      if [[ "$status" == 0 ]]; then
        status=$cleanup_status
        failed_phase=l1-destroy
      fi
    fi
    if [[ "$status" != 0 ]]; then
      result=failed
    fi
    record_result "$base" "$base_reference" "$base_identity" "$started_at" \
      "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$result" "$failed_phase" "$cleanup_result" \
      || record_status=$?
    if [[ "$status" == 0 && "$record_status" != 0 ]]; then
      return "$record_status"
    fi
    return "$status"
  }
  trap cleanup_l1 RETURN

  printf 'Starting %s L1 compatibility host\n' "$base"
  if ! "$VM_BINARY" --state-dir "$state_dir" stack up -f "$stack_file"; then
    failed_phase=l1-start
    return 1
  fi
  if ! "$VM_BINARY" --state-dir "$state_dir" shell l1 -- \
      sh -ceu '. /etc/os-release; test "$VERSION_ID" = "$1"' -- "$(base_version "$base")"; then
    failed_phase=base-version
    return 1
  fi
  if ! stage_l1_vm_binary \
      "$VM_BINARY" "$state_dir" "$VM_BINARY"; then
    failed_phase=payload-copy
    return 1
  fi
  if [[ -n "${VM_INTEGRATION_PASST_ARTIFACT_DIRECTORY:-}" ]] && \
      ! stage_l1_passt_binary \
        "$VM_BINARY" "$state_dir" "$VM_INTEGRATION_PASST_ARTIFACT_DIRECTORY"; then
    failed_phase=passt-copy
    return 1
  fi

  local -a host_setup=(/usr/local/bin/vm host setup --apply --user-id 1000)
  if [[ "$base" == rocky-* ]]; then
    host_setup+=(--skip-deps)
  fi
  local host_setup_started=$SECONDS
  if ! run_l1_host_setup \
      "$VM_BINARY" "$state_dir" "${host_setup[@]}"; then
    printf 'L1 host setup failed after %d seconds.\n' \
      "$((SECONDS - host_setup_started))" >&2
    failed_phase=host-setup
    return 1
  fi
  printf 'L1 host setup completed after %d seconds.\n' \
    "$((SECONDS - host_setup_started))"

  if ! run_l1_native_setup "$VM_BINARY" "$state_dir" "$base"; then
    failed_phase=native-host-setup
    return 1
  fi

  local cycle
  for cycle in 1 2; do
    if ! "$VM_BINARY" --state-dir "$state_dir" shell l1 -- /usr/local/bin/vm setup; then
      failed_phase="daemon-setup-$cycle"
      return 1
    fi
    if ! "$VM_BINARY" --state-dir "$state_dir" shell l1 -- /usr/local/bin/vm doctor; then
      failed_phase="doctor-$cycle"
      return 1
    fi
  done
  if ! "$VM_BINARY" --state-dir "$state_dir" shell l1 -- sh -ceu '
      systemctl --user is-active --quiet vm-daemon.service
      socket_path="${XDG_RUNTIME_DIR:?XDG_RUNTIME_DIR is required}/vm/daemon.sock"
      for _ in $(seq 1 100); do
        if test -S "$socket_path"; then
          exit 0
        fi
        sleep 0.1
      done
      printf "vm daemon did not create %s\n" "$socket_path" >&2
      exit 1
    '; then
    failed_phase=daemon-active
    return 1
  fi
  if ! "$VM_BINARY" --state-dir "$state_dir" shell l1 -- \
      /usr/local/bin/vm network list; then
    failed_phase=daemon-command
    return 1
  fi
}

start_vm_daemon "$VM_BINARY" "$RUN_ROOT/vm-daemon.log"
mapfile -t bases < <(integration_bases)
for base in "${bases[@]}"; do
  run_base "$base"
done

printf 'L1 host compatibility run %s passed.\n' "$RUN_ID"

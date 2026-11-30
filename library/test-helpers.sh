#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_LIBRARY_TEST_VM_BINARY:?VM_LIBRARY_TEST_VM_BINARY is required}"
: "${VM_LIBRARY_TEST_STATE_DIR:?VM_LIBRARY_TEST_STATE_DIR is required}"

library_test_vm() {
  "$VM_LIBRARY_TEST_VM_BINARY" --state-dir "$VM_LIBRARY_TEST_STATE_DIR" "$@"
}

library_test_vm_with_timeout() {
  local timeout_seconds=$1
  shift
  timeout --foreground --kill-after=5s "${timeout_seconds}s" \
    "$VM_LIBRARY_TEST_VM_BINARY" --state-dir "$VM_LIBRARY_TEST_STATE_DIR" "$@"
}

LIBRARY_TEST_ACTIVE_SECTION=
LIBRARY_TEST_ACTIVE_SECTION_STARTED_AT=

library_test_section_start() {
  local name=$1

  if [[ -n "$LIBRARY_TEST_ACTIVE_SECTION" ]]; then
    printf 'Library test section cannot start while another section is active.\n' >&2
    printf '  active section: %s\n' "$LIBRARY_TEST_ACTIVE_SECTION" >&2
    printf '  requested section: %s\n' "$name" >&2
    return 1
  fi

  LIBRARY_TEST_ACTIVE_SECTION=$name
  LIBRARY_TEST_ACTIVE_SECTION_STARTED_AT=$SECONDS
  if [[ "${GITHUB_ACTIONS:-}" == true ]]; then
    printf '::group::Library test task: %s\n' "$name"
  fi
  printf 'Library test task started: %s\n' "$name"
}

library_test_section_pass() {
  local name=$LIBRARY_TEST_ACTIVE_SECTION
  local started_at=$LIBRARY_TEST_ACTIVE_SECTION_STARTED_AT

  [[ -n "$name" ]] || {
    printf 'Library test section pass has no active section.\n' >&2
    return 1
  }

  printf 'Library test task passed: %s (elapsed: %ss)\n' \
    "$name" "$((SECONDS - started_at))"
  if [[ "${GITHUB_ACTIONS:-}" == true ]]; then
    printf '::endgroup::\n'
  fi
  LIBRARY_TEST_ACTIVE_SECTION=
  LIBRARY_TEST_ACTIVE_SECTION_STARTED_AT=
}

library_test_section_fail() {
  local status=$1
  local name=$LIBRARY_TEST_ACTIVE_SECTION
  local started_at=$LIBRARY_TEST_ACTIVE_SECTION_STARTED_AT

  [[ -n "$name" ]] || return 0

  printf 'Library test task failed: %s\n' "$name" >&2
  printf '  exit status: %s\n' "$status" >&2
  printf '  elapsed seconds: %s\n' "$((SECONDS - started_at))" >&2
  if [[ "${GITHUB_ACTIONS:-}" == true ]]; then
    printf '::endgroup::\n'
  fi
  LIBRARY_TEST_ACTIVE_SECTION=
  LIBRARY_TEST_ACTIVE_SECTION_STARTED_AT=
}

library_test_task() {
  local name=$1 status
  shift

  library_test_section_start "$name" || return

  if "$@"; then
    library_test_section_pass
    return 0
  else
    status=$?
  fi

  library_test_section_fail "$status"
  return "$status"
}

validate_library_image_layers() {
  local image=$1 expected=$2 label=$3 status
  local layer_output
  local -a layers=()

  if layer_output=$(library_test_vm image layers "$image"); then
    :
  else
    status=$?
    return "$status"
  fi
  mapfile -t layers <<<"$layer_output"
  if [[ ${#layers[@]} -ne "$expected" ]]; then
    printf '%s has %s layers; expected %s.\n' \
      "$label" "${#layers[@]}" "$expected" >&2
    return 1
  fi
}

print_guest_service_diagnostics() {
  local machine=$1 unit=$2
  local timeout_seconds=${VM_LIBRARY_TEST_DIAGNOSTIC_TIMEOUT_SECONDS:-30}
  local status

  if [[ ! "$timeout_seconds" =~ ^[1-9][0-9]*$ ]]; then
    printf 'Library test diagnostic timeout is invalid.\n' >&2
    printf '  timeout seconds: %s\n' "$timeout_seconds" >&2
    return 1
  fi

  printf 'Guest service diagnostics:\n' >&2
  printf '  machine: %s\n' "$machine" >&2
  printf '  unit: %s\n' "$unit" >&2
  if library_test_vm_with_timeout "$timeout_seconds" shell "$machine" -- sh -ceu '
    unit=$1
    if ! systemctl show "$unit" \
        --property=LoadState \
        --property=ActiveState \
        --property=SubState \
        --property=Result \
        --no-pager; then
      printf "systemctl show failed for %s\n" "$unit" >&2
    fi
    if ! systemctl status "$unit" --no-pager --lines=40; then
      printf "systemctl status returned a nonzero status for %s\n" "$unit" >&2
    fi
    if ! sudo journalctl --boot --unit "$unit" --no-pager --lines=100; then
      printf "journalctl could not read logs for %s\n" "$unit" >&2
    fi
  ' sh "$unit" >&2; then
    return 0
  else
    status=$?
  fi

  printf 'Guest service diagnostics could not be collected.\n' >&2
  printf '  machine: %s\n' "$machine" >&2
  printf '  unit: %s\n' "$unit" >&2
  printf '  exit status: %s\n' "$status" >&2
  return 0
}

wait_for_guest_service() {
  local machine=$1 unit=$2
  local timeout_seconds=${3:-${VM_LIBRARY_TEST_SERVICE_TIMEOUT_SECONDS:-120}}
  local started_at=$SECONDS deadline probe_timeout sleep_seconds status=0
  local state= last_state='not probed' last_status='not available'

  if [[ ! "$timeout_seconds" =~ ^[1-9][0-9]*$ ]]; then
    printf 'Guest service readiness timeout is invalid.\n' >&2
    printf '  machine: %s\n' "$machine" >&2
    printf '  unit: %s\n' "$unit" >&2
    printf '  timeout seconds: %s\n' "$timeout_seconds" >&2
    return 1
  fi

  deadline=$((started_at + timeout_seconds))
  while (( SECONDS < deadline )); do
    probe_timeout=$((deadline - SECONDS))
    if (( probe_timeout > 15 )); then
      probe_timeout=15
    fi

    if state=$(library_test_vm_with_timeout "$probe_timeout" \
        shell "$machine" -- systemctl is-active "$unit" 2>&1); then
      status=0
    else
      status=$?
    fi
    state=${state//$'\r'/}
    last_state=${state//$'\n'/; }
    last_status=$status

    if [[ "$state" == active && "$status" == 0 ]]; then
      printf 'Guest service is ready: %s/%s (%ss).\n' \
        "$machine" "$unit" "$((SECONDS - started_at))"
      return 0
    fi

    if [[ "$state" == failed || "$state" == unknown || "$status" == 4 ]]; then
      printf 'Guest service entered a terminal state before becoming ready.\n' >&2
      printf '  machine: %s\n' "$machine" >&2
      printf '  unit: %s\n' "$unit" >&2
      printf '  state: %s\n' "${last_state:-empty response}" >&2
      printf '  exit status: %s\n' "$status" >&2
      print_guest_service_diagnostics "$machine" "$unit"
      return 1
    fi

    if (( SECONDS < deadline )); then
      sleep_seconds=$((deadline - SECONDS))
      if (( sleep_seconds > 2 )); then
        sleep_seconds=2
      fi
      sleep "$sleep_seconds"
    fi
  done

  printf 'Timed out waiting for a guest service to become ready.\n' >&2
  printf '  machine: %s\n' "$machine" >&2
  printf '  unit: %s\n' "$unit" >&2
  printf '  timeout seconds: %s\n' "$timeout_seconds" >&2
  printf '  last state: %s\n' "${last_state:-empty response}" >&2
  printf '  last exit status: %s\n' "$last_status" >&2
  print_guest_service_diagnostics "$machine" "$unit"
  return 1
}

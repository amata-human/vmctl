#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly REPOSITORY_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=../library/process-cleanup.sh
. "$REPOSITORY_DIR/library/process-cleanup.sh"

fixture=$(mktemp -d)
readonly fixture
child_pid=
cleanup() {
  local status=$? cleanup_status=0 wait_status=0
  trap - EXIT INT TERM
  if [[ -n "$child_pid" ]] && kill -0 "$child_pid" 2>/dev/null; then
    if ! kill -KILL "$child_pid" 2>/dev/null; then
      printf 'Fixture process could not be stopped during cleanup: %s\n' \
        "$child_pid" >&2
      cleanup_status=1
    fi
  fi
  if [[ -n "$child_pid" ]]; then
    wait "$child_pid" 2>/dev/null || wait_status=$?
    case "$wait_status" in
      0 | 137 | 143) ;;
      *)
        printf 'Fixture process exited with status %s during cleanup.\n' \
          "$wait_status" >&2
        cleanup_status=1
        ;;
    esac
  fi
  if ! rm -rf -- "$fixture"; then
    printf 'Fixture directory could not be removed: %s\n' "$fixture" >&2
    cleanup_status=1
  fi
  if [[ "$status" == 0 && "$cleanup_status" != 0 ]]; then
    status=$cleanup_status
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

fail() {
  printf 'Library test process-cleanup regression failed\n' >&2
  printf '  reason: %s\n' "$1" >&2
  return 1
}

wait_until_ready() {
  local ready_file=$1 attempt
  for ((attempt = 0; attempt < 100; attempt++)); do
    [[ -f "$ready_file" ]] && return 0
    if ! sleep 0.01; then
      printf 'Fixture readiness wait was interrupted: %s\n' "$ready_file" >&2
      return 1
    fi
  done
  printf 'Fixture process did not become ready: %s\n' "$ready_file" >&2
  return 1
}

cooperative_ready="$fixture/cooperative.ready"
bash -c 'trap "exit 0" TERM; : > "$1"; while :; do :; done' _ "$cooperative_ready" &
child_pid=$!
wait_until_ready "$cooperative_ready"
stop_library_test_process "$child_pid" 'Library test cooperative daemon' 1 \
  2>"$fixture/cooperative.stderr" \
  || fail 'a cooperative daemon did not stop after SIGTERM'
child_pid=
[[ ! -s "$fixture/cooperative.stderr" ]] \
  || fail 'a cooperative daemon produced a cleanup warning'

resistant_ready="$fixture/resistant.ready"
bash -c 'trap "" TERM; : > "$1"; while :; do :; done' _ "$resistant_ready" &
child_pid=$!
wait_until_ready "$resistant_ready"
stop_library_test_process "$child_pid" 'Library test TERM-resistant daemon' 1 \
  2>"$fixture/resistant.stderr" \
  || fail 'a TERM-resistant daemon was not recovered with SIGKILL'
child_pid=
grep -Fxq \
  'warning: Library test TERM-resistant daemon did not exit within 1s after SIGTERM; sending SIGKILL.' \
  "$fixture/resistant.stderr" \
  || fail 'SIGKILL escalation did not emit the expected warning'

check_failed_exit_trap() {
  local mode=$1 expected_cleanup_status=$2 shell_status=0
  local case_directory="$fixture/exit-trap-$mode"
  mkdir -m 0700 -- "$case_directory"
  bash -s -- "$REPOSITORY_DIR/library/process-cleanup.sh" "$mode" "$case_directory" \
    >"$case_directory/stdout" 2>"$case_directory/stderr" <<'SH' || shell_status=$?
set -euo pipefail
. "$1"
mode=$2
case_directory=$3
child_pid=
cleanup() {
  local status=$? cleanup_status=0
  trap - EXIT INT TERM
  if [[ -n "$child_pid" ]]; then
    if stop_library_test_process "$child_pid" 'EXIT-trap fixture' 1; then
      cleanup_status=0
    else
      cleanup_status=$?
    fi
  fi
  printf '%s\n' "$cleanup_status" >"$case_directory/status"
  exit "$status"
}
trap cleanup EXIT
case "$mode" in
  running)
    # Do not signal a child that is still starting. Install its TERM handler
    # before publishing readiness, just as the cooperative daemon fixture does.
    ready_file="$case_directory/running.ready"
    bash -c 'trap "exit 0" TERM; : > "$1"; while :; do :; done' _ "$ready_file" &
    child_pid=$!
    for ((attempt = 0; attempt < 100; attempt++)); do
      [[ -f "$ready_file" ]] && break
      sleep 0.01
    done
    if [[ ! -f "$ready_file" ]]; then
      printf 'EXIT-trap fixture did not become ready: %s\n' "$ready_file" >&2
      exit 1
    fi
    ;;
  exited | failed)
    child_status=0
    if [[ "$mode" == failed ]]; then child_status=9; fi
    (exit "$child_status") &
    child_pid=$!
    observed=0
    wait "$child_pid" || observed=$?
    [[ "$observed" == "$child_status" ]]
    ;;
  *) exit 2 ;;
esac
exit 7
SH
  [[ "$shell_status" == 7 ]] \
    || fail "the $mode EXIT-trap fixture did not preserve its original failure"
  [[ $(cat "$case_directory/status") == "$expected_cleanup_status" ]] \
    || fail "the $mode child returned an incorrect cleanup status inside a failing EXIT trap"
  if [[ "$mode" == failed ]]; then
    grep -Fxq 'EXIT-trap fixture exited with status 9 during cleanup.' \
      "$case_directory/stderr" \
      || fail 'a failed child lost its cleanup diagnostic inside an EXIT trap'
  else
    if [[ -s "$case_directory/stderr" ]]; then
      cat "$case_directory/stderr" >&2
      fail "the $mode child emitted an unexpected cleanup diagnostic inside an EXIT trap"
    fi
  fi
}

check_failed_exit_trap running 0
check_failed_exit_trap exited 0
check_failed_exit_trap failed 1

printf 'Library test daemon cleanup handles SIGTERM, SIGKILL, and failing EXIT traps.\n'

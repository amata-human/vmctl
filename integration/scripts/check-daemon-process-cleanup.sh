#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

fixture=$(mktemp -d)
readonly fixture
child_pid=
cleanup() {
  local status=$? wait_status=0
  trap - EXIT INT TERM
  if [[ -n "$child_pid" ]] && kill -0 "$child_pid" 2>/dev/null; then
    if ! kill -KILL "$child_pid" 2>/dev/null; then
      printf 'Fixture daemon could not be stopped during cleanup: %s\n' \
        "$child_pid" >&2
      status=1
    fi
  fi
  if [[ -n "$child_pid" ]]; then
    wait "$child_pid" 2>/dev/null || wait_status=$?
    case "$wait_status" in
      0 | 137 | 143) ;;
      *)
        printf 'Fixture daemon exited with status %s during cleanup.\n' \
          "$wait_status" >&2
        status=1
        ;;
    esac
  fi
  if ! rm -rf -- "$fixture"; then
    printf 'Fixture directory could not be removed: %s\n' "$fixture" >&2
    status=1
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

fail() {
  printf 'Integration daemon cleanup regression failed\n' >&2
  printf '  reason: %s\n' "$1" >&2
  return 1
}

ready_file="$fixture/daemon.ready"
bash -c 'trap "" TERM; : > "$1"; while :; do :; done' _ "$ready_file" &
child_pid=$!
for _ in {1..100}; do
  [[ -f "$ready_file" ]] && break
  sleep 0.01
done
[[ -f "$ready_file" ]] || fail 'the fixture daemon did not become ready'

VM_INTEGRATION_DAEMON_PID=$child_pid
export VM_INTEGRATION_DAEMON_PID
stop_vm_daemon 1 2>"$fixture/daemon.stderr" \
  || fail 'a TERM-resistant daemon was not recovered with SIGKILL'
child_pid=

grep -Fxq \
  'warning: VM integration daemon did not exit within 1s after SIGTERM; sending SIGKILL.' \
  "$fixture/daemon.stderr" \
  || fail 'SIGKILL escalation did not emit the expected warning'

printf 'Integration daemon cleanup escalates from SIGTERM to SIGKILL within a bounded interval.\n'

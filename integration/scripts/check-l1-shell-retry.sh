#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

work_root=$(mktemp -d "${TMPDIR:-/tmp}/vm-l1-shell-retry.XXXXXX")
readonly work_root
cleanup() {
  rm -rf -- "$work_root"
}
trap cleanup EXIT

sleep_count=0
clock_seconds=0
l1_now_seconds() {
  printf '%d\n' "$clock_seconds"
}
sleep() {
  local duration=$1
  sleep_count=$((sleep_count + 1))
  clock_seconds=$((clock_seconds + duration))
}

attempt_count=0
disconnect_once() {
  attempt_count=$((attempt_count + 1))
  if [[ "$attempt_count" == 1 ]]; then
    return 255
  fi
}

readonly success_stderr="$work_root/success.stderr"
if ! retry_vm_shell_on_disconnect disconnect_once 2>"$success_stderr"; then
  printf 'L1 vm shell retry did not recover from a transient disconnect.\n' >&2
  exit 1
fi
if [[ "$attempt_count" != 2 || "$sleep_count" != 1 ]]; then
  printf 'L1 vm shell transient disconnect used unexpected retry counts.\n' >&2
  printf '  attempts: %d\n  delays: %d\n' "$attempt_count" "$sleep_count" >&2
  exit 1
fi
if [[ "$(<"$success_stderr")" != \
    'vm shell disconnected with status 255; retrying attempt 2 of 10' ]]; then
  printf 'L1 vm shell transient disconnect emitted an unexpected warning.\n' >&2
  exit 1
fi

attempt_count=0
sleep_count=0
disconnect_forever() {
  attempt_count=$((attempt_count + 1))
  return 255
}

readonly failure_stderr="$work_root/failure.stderr"
set +e
retry_vm_shell_on_disconnect disconnect_forever 2>"$failure_stderr"
status=$?
set -e
if [[ "$status" != 255 ]]; then
  printf 'L1 vm shell persistent disconnect returned %d; expected 255.\n' \
    "$status" >&2
  exit 1
fi
if [[ "$attempt_count" != "$L1_VM_SHELL_MAX_ATTEMPTS" \
    || "$sleep_count" != "$((L1_VM_SHELL_MAX_ATTEMPTS - 1))" ]]; then
  printf 'L1 vm shell persistent disconnect used unexpected retry counts.\n' >&2
  printf '  attempts: %d\n  delays: %d\n' "$attempt_count" "$sleep_count" >&2
  exit 1
fi

attempt_count=0
sleep_count=0
ordinary_failure() {
  attempt_count=$((attempt_count + 1))
  return 42
}

readonly ordinary_stderr="$work_root/ordinary.stderr"
set +e
retry_vm_shell_on_disconnect ordinary_failure 2>"$ordinary_stderr"
status=$?
set -e
if [[ "$status" != 42 || "$attempt_count" != 1 || "$sleep_count" != 0 ]]; then
  printf 'L1 vm shell ordinary failure was unexpectedly retried.\n' >&2
  exit 1
fi
if [[ -s "$ordinary_stderr" ]]; then
  printf 'L1 vm shell ordinary failure emitted a retry warning.\n' >&2
  exit 1
fi

readonly staged_source="$work_root/vm"
readonly staged_directory="$work_root/installed"
install -d "$staged_directory"
printf 'candidate-vm-binary\n' >"$staged_source"
stage_vm() {
  if [[ "$#" != 11 || "${*:1:8}" != '--state-dir /state shell l1 -- sudo sh -ceu' \
      || "${10}" != -- || "${11}" != /usr/local/bin ]]; then
    printf 'L1 candidate binary was not staged at the system executable path.\n' >&2
    return 1
  fi
  # SSH can hand the guest a socket as stdin. Opening /dev/stdin again fails
  # for that descriptor; execute the actual guest script with a socket here.
  python3 -c '
import socket
import subprocess
import sys
sender, receiver = socket.socketpair()
try:
    sender.sendall(sys.stdin.buffer.read())
    sender.shutdown(socket.SHUT_WR)
    result = subprocess.run(["sh", "-ceu", sys.argv[1], "--", sys.argv[2]], stdin=receiver)
finally:
    sender.close()
    receiver.close()
sys.exit(result.returncode)
' "${9}" "$staged_directory"
}
if ! stage_l1_vm_binary stage_vm /state "$staged_source"; then
  printf 'L1 candidate binary staging failed.\n' >&2
  exit 1
fi
if ! cmp -s "$staged_source" "$staged_directory/vm" \
    || [[ "$(stat -c '%a' "$staged_directory/vm")" != 755 ]]; then
  printf 'L1 candidate binary staging changed its payload or executable mode.\n' >&2
  exit 1
fi
if compgen -G "$staged_directory/.vm.*" >/dev/null; then
  printf 'L1 candidate binary staging leaked its temporary file.\n' >&2
  exit 1
fi

# Test the orchestration independently of a real guest or hypervisor.
(
  calls=()
  fail_first=false
  run_l1_host_setup() {
    calls+=("$*")
    if [[ "$fail_first" == true ]]; then
      return 42
    fi
  }
  for base in debian-13 ubuntu-24.04; do
    calls=()
    run_l1_native_setup fake-vm /state "$base"
    if [[ "${#calls[@]}" != 2 \
        || "${calls[0]}" != 'fake-vm /state /usr/local/bin/vm host setup --apply --user-id 1000 --native-devices' \
        || "${calls[1]}" != "${calls[0]} --skip-deps" ]]; then
      printf 'Native setup did not install and reapply on %s.\n' "$base" >&2
      exit 1
    fi
  done
  calls=()
  for base in ubuntu-22.04 ubuntu-26.04 rocky-10.2; do
    run_l1_native_setup fake-vm /state "$base"
  done
  if [[ "${#calls[@]}" != 0 ]]; then
    printf 'Native setup ran outside its selected OS matrix.\n' >&2
    exit 1
  fi
  fail_first=true
  if run_l1_native_setup fake-vm /state debian-13; then
    printf 'Native setup ignored installation failure.\n' >&2
    exit 1
  else
    status=$?
  fi
  if [[ "$status" != 42 || "${#calls[@]}" != 1 ]]; then
    printf 'Native setup did not preserve failure or skip reapplication.\n' >&2
    exit 1
  fi
)

printf 'L1 vm shell disconnect retry check passed.\n'

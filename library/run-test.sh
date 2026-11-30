#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly LIBRARY_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$LIBRARY_DIR/.." && pwd)"
readonly CATALOG_TOOL="${VM_LIBRARY_CATALOG_TOOL:-$REPOSITORY_DIR/build/bin/vm-library}"
# shellcheck source=../integration/scripts/library-reference.sh
. "$REPOSITORY_DIR/integration/scripts/library-reference.sh"
# shellcheck source=process-cleanup.sh
. "$LIBRARY_DIR/process-cleanup.sh"
[[ -x "$CATALOG_TOOL" ]] || {
  printf 'Repository-built library catalog tool is missing: %s\n' "$CATALOG_TOOL" >&2
  printf '  hint: run just build before listing or running library tests\n' >&2
  exit 1
}

validate_image_checksums() {
  local template checksum_line checksum_count=0
  while IFS= read -r template; do
    while IFS= read -r checksum_line; do
      checksum_count=$((checksum_count + 1))
      if [[ "$checksum_line" == *'var.vm_parent_checksum'* ]]; then
        continue
      fi
      if [[ "$checksum_line" == *'var.ubuntu_image_checksum'* \
          && $(grep -Ec 'default[[:space:]]*=[[:space:]]*"file:https://' "$template") -gt 0 ]]; then
        continue
      fi
      printf 'Library Packer image has no source-local checksum contract: %s\n' \
        "$template" >&2
      printf '  checksum declaration: %s\n' "$checksum_line" >&2
      printf '  hint: use the source-local checksum manifest or vm_parent_checksum\n' >&2
      return 1
    done < <(grep -E '^[[:space:]]*iso_checksum[[:space:]]*=' "$template" || true)
  done < <(find "$LIBRARY_DIR" -type f -name 'Image.pkr.hcl' -print | sort)
  if (( checksum_count == 0 )); then
    printf 'Library Packer image checksum declarations are missing.\n' >&2
    return 1
  fi
}

validate_ssh_probe_timeouts() {
  local template line timeout_seconds ssh_probe_count=0
  while IFS= read -r -d '' template; do
    while IFS= read -r line; do
      [[ "$line" == *'provider = "ssh"'* ]] || continue
      ssh_probe_count=$((ssh_probe_count + 1))
      if [[ ! "$line" =~ timeout[[:space:]]*=[[:space:]]*\"([0-9]+)s\" ]]; then
        printf 'Library SSH readiness probe has no seconds-based timeout: %s\n' "$template" >&2
        return 1
      fi
      timeout_seconds=${BASH_REMATCH[1]}
      if (( timeout_seconds < 30 )); then
        printf 'Library SSH readiness probe timeout is too short for software emulation: %s (%ss)\n' \
          "$template" "$timeout_seconds" >&2
        return 1
      fi
    done <"$template"
  done < <(find "$LIBRARY_DIR" -type f -name '*.pkr.hcl' -print0 | sort -z)
  if (( ssh_probe_count == 0 )); then
    printf 'Library image templates declare no SSH readiness probes.\n' >&2
    return 1
  fi
}

library_test_cases() {
  local key case_dir keys
  keys=$("$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" tests) || return
  while IFS= read -r key; do
    [[ -n "$key" ]] || continue
    case_dir=$("$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" \
      test "$key" source) || return
    printf '%s\t%s\n' "$key" "$case_dir"
  done <<<"$keys"
}

list_tests() {
  local key case_dir
  while IFS=$'\t' read -r key case_dir; do
    printf '%s\n' "$key"
  done < <(library_test_cases) | LC_ALL=C sort
}

library_runtime_parent() {
  local parent=${VM_LIBRARY_TEST_RUNTIME_PARENT:-${TMPDIR:-/tmp}}
  parent=${parent%/}
  case "$parent" in
    /*) ;;
    *) printf 'Library test runtime parent must be absolute: %s\n' "$parent" >&2; return 1 ;;
  esac
  [[ "$parent" != / ]] \
    || { printf 'Refusing broad library test runtime parent: %s\n' "$parent" >&2; return 1; }
  [[ -d "$parent" && -w "$parent" ]] \
    || { printf 'Library test runtime parent must be a writable directory: %s\n' "$parent" >&2; return 1; }
  printf '%s\n' "$parent"
}

validate_runtime_socket_length() {
  local runtime_dir=$1
  local socket_path="$runtime_dir/vm/00000000-0000-0000-0000-000000000000/AAAAAAAAAAAAAAAAAAAAAA/guest-agent.sock"
  if (( ${#socket_path} >= 108 )); then
    printf 'Library test runtime path is too long for a QEMU UNIX socket: %s\n' "$socket_path" >&2
    printf 'Set VM_LIBRARY_TEST_RUNTIME_PARENT to a shorter owner-writable directory.\n' >&2
    return 1
  fi
}

resolve_test() {
  local requested=$1 key case_dir
  while IFS=$'\t' read -r key case_dir; do
    if [[ "$key" == "$requested" ]]; then
      printf '%s\n' "$case_dir"
      return 0
    fi
  done < <(library_test_cases)
  printf 'Unknown library test: %s\n' "$requested" >&2
  printf 'Available library tests:\n' >&2
  while IFS= read -r key; do
    printf '  %s\n' "$key" >&2
  done < <(list_tests)
  return 2
}

if [[ ${1:-} == --list ]]; then
  [[ $# -eq 1 ]] || { printf 'Usage: %s --list\n' "$0" >&2; exit 2; }
  list_tests
  exit 0
fi

if [[ ${1:-} == --check ]]; then
  [[ $# -eq 1 ]] || { printf 'Usage: %s --check\n' "$0" >&2; exit 2; }
  check_vm_binary=${VM_LIBRARY_TEST_VM_BINARY:-$REPOSITORY_DIR/build/bin/vm}
  case "$check_vm_binary" in
    /*) ;;
    *) check_vm_binary="$REPOSITORY_DIR/$check_vm_binary" ;;
  esac
  [[ -x "$check_vm_binary" ]] || { printf 'Repository-built vm is missing: %s\n' "$check_vm_binary" >&2; exit 1; }
  command -v timeout >/dev/null \
    || { printf 'timeout is required for bounded library readiness checks.\n' >&2; exit 1; }
  bash -n "$LIBRARY_DIR/test-helpers.sh"
  "$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" validate >/dev/null
  check_runtime_parent=$(library_runtime_parent)
  validate_runtime_socket_length "$check_runtime_parent/vm-library-test.XXXXXX"
  validate_image_checksums
  validate_ssh_probe_timeouts
  install -d -m 0700 "$REPOSITORY_DIR/.state"
  check_state=$(mktemp -d "$REPOSITORY_DIR/.state/.library-test-check.XXXXXX")
  case "$check_state" in
    "$REPOSITORY_DIR"/.state/.library-test-check.*) ;;
    *) printf 'Refusing unsafe library test check path: %s\n' "$check_state" >&2; exit 1 ;;
  esac
  trap 'rm -rf -- "$check_state"' EXIT
  declare -A seen_keys=()
  while IFS=$'\t' read -r key case_dir; do
    [[ "$key" =~ ^[a-z0-9][a-z0-9./-]*$ && "$key" != *..* ]] \
      || { printf 'Invalid library test key: %s\n' "$key" >&2; exit 1; }
    [[ -z ${seen_keys[$key]+present} ]] \
      || { printf 'Duplicate library test key: %s\n' "$key" >&2; exit 1; }
    seen_keys[$key]=1
    [[ -f "$case_dir/test.sh" ]] \
      || { printf 'Library test script is missing: %s/test.sh\n' "$case_dir" >&2; exit 1; }
    bash -n "$case_dir/test.sh"
    if [[ -f "$case_dir/prepare.sh" ]]; then
      bash -n "$case_dir/prepare.sh"
    fi
    image_count=0
    case_images=$("$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" \
      test "$key" images)
    while IFS= read -r image; do
      [[ -n "$image" ]] || continue
      [[ "$image" =~ ^library/[a-z0-9][a-z0-9./-]*$ && "$image" != *..* ]] \
        || { printf 'Invalid image in %s/images: %s\n' "$case_dir" "$image" >&2; exit 1; }
      image_count=$((image_count + 1))
    done <<<"$case_images"
    [[ "$image_count" -gt 0 ]] \
      || { printf 'Library test image list is empty: %s/images\n' "$case_dir" >&2; exit 1; }
    "$check_vm_binary" --state-dir "$check_state" stack validate -f "$case_dir/vm.yaml"
  done < <(library_test_cases)
  printf 'Library test definitions are valid.\n'
  exit 0
fi

if [[ ${1:-} == --all ]]; then
  [[ $# -eq 1 ]] || { printf 'Usage: %s --all\n' "$0" >&2; exit 2; }
  mapfile -t test_keys < <(list_tests)
  for test_key in "${test_keys[@]}"; do
    bash "$0" "$test_key"
  done
  exit 0
fi

if [[ $# -ne 1 ]]; then
  printf 'Usage: %s <test-key>|--list|--check|--all\n' "$0" >&2
  exit 2
fi
readonly TEST_KEY=$1
readonly TEST_DIR="$(resolve_test "$TEST_KEY")"
readonly STACK_FILE="$TEST_DIR/vm.yaml"
readonly TEST_SCRIPT="$TEST_DIR/test.sh"

[[ -f "$TEST_SCRIPT" ]] || { printf 'Library test script is missing: %s\n' "$TEST_SCRIPT" >&2; exit 1; }

vm_binary=${VM_LIBRARY_TEST_VM_BINARY:-$REPOSITORY_DIR/build/bin/vm}
case "$vm_binary" in
  /*) ;;
  *) vm_binary="$REPOSITORY_DIR/$vm_binary" ;;
esac
readonly VM_BINARY=$vm_binary
[[ -x "$VM_BINARY" ]] || { printf 'Repository-built vm is missing: %s\n' "$VM_BINARY" >&2; exit 1; }
command -v timeout >/dev/null \
  || { printf 'timeout is required for bounded library readiness checks.\n' >&2; exit 1; }

state_dir=${VM_LIBRARY_TEST_STATE_DIR:-$REPOSITORY_DIR/.state}
case "$state_dir" in
  /*) ;;
  *) state_dir="$REPOSITORY_DIR/$state_dir" ;;
esac
readonly STATE_DIR=$state_dir
install -d -m 0700 "$STATE_DIR"

diagnostics_dir=${VM_LIBRARY_TEST_DIAGNOSTICS_DIR:-}
if [[ -n "$diagnostics_dir" ]]; then
  case "$diagnostics_dir" in
    /*) ;;
    *) diagnostics_dir="$REPOSITORY_DIR/$diagnostics_dir" ;;
  esac
  [[ "$diagnostics_dir" != / ]] \
    || { printf 'Refusing broad library test diagnostics directory: %s\n' "$diagnostics_dir" >&2; exit 1; }
fi
readonly DIAGNOSTICS_DIR=$diagnostics_dir

export VM_LIBRARY_TEST_VM_BINARY="$VM_BINARY"
export VM_LIBRARY_TEST_STATE_DIR="$STATE_DIR"
export VM_LIBRARY_TEST_STACK="$STACK_FILE"
export VM_LIBRARY_TEST_HELPERS="$LIBRARY_DIR/test-helpers.sh"
export VM_LIBRARY_TEST_KEY="$TEST_KEY"
# shellcheck source=test-helpers.sh
. "$VM_LIBRARY_TEST_HELPERS"

ambient_runtime_dir=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
case "$ambient_runtime_dir" in
  /*) ;;
  *) printf 'Ambient runtime directory must be absolute: %s\n' "$ambient_runtime_dir" >&2; exit 1 ;;
esac
readonly AMBIENT_DAEMON_SOCKET="$ambient_runtime_dir/vm/daemon.sock"
export VM_LIBRARY_TEST_AMBIENT_RUNTIME_DIR="$ambient_runtime_dir"

runtime_parent=$(library_runtime_parent)
runtime_dir=$(mktemp -d "$runtime_parent/vm-library-test.XXXXXX")
case "$runtime_dir" in
  "$runtime_parent"/vm-library-test.*) ;;
  *) printf 'Refusing unsafe library test runtime path: %s\n' "$runtime_dir" >&2; exit 1 ;;
esac
validate_runtime_socket_length "$runtime_dir"
readonly RUNTIME_DIR=$runtime_dir
export XDG_RUNTIME_DIR="$RUNTIME_DIR"

daemon_pid=
power_daemon_pid=
power_runtime_dir=
stack_touched=0
print_qemu_failure_logs() {
  local log_path
  for log_path in "$RUNTIME_DIR"/vm/*/qemu.log; do
    [[ -f "$log_path" ]] || continue
    printf 'Library test QEMU log captured after failure (%s):\n' "$log_path" >&2
    if ! sed -n '1,200p' "$log_path" >&2; then
      printf 'Library test QEMU log could not be read: %s\n' "$log_path" >&2
      return 1
    fi
  done
}
copy_failure_log() {
  local source=$1 destination=$2
  [[ -f "$source" ]] || return 0
  if install -m 0600 "$source" "$destination"; then
    return 0
  fi
  printf 'Library test failure log could not be retained.\n' >&2
  printf '  source log: %s\n' "$source" >&2
  printf '  artifact log: %s\n' "$destination" >&2
  return 1
}
capture_failure_diagnostics() {
  local status=$1 capture_status=0 log_path machine_id destination
  [[ -n "$DIAGNOSTICS_DIR" ]] || return 0

  if [[ -L "$DIAGNOSTICS_DIR" ]]; then
    printf 'Refusing symlinked library test diagnostics directory: %s\n' \
      "$DIAGNOSTICS_DIR" >&2
    return 1
  fi
  if ! install -d -m 0700 "$DIAGNOSTICS_DIR"; then
    printf 'Library test diagnostics directory could not be created: %s\n' \
      "$DIAGNOSTICS_DIR" >&2
    return 1
  fi
  if ! {
    printf 'test: %s\n' "$TEST_KEY"
    printf 'exit status: %s\n' "$status"
    printf 'stack definition: %s\n' "$STACK_FILE"
  } >"$DIAGNOSTICS_DIR/summary.txt"; then
    printf 'Library test diagnostic summary could not be written: %s\n' \
      "$DIAGNOSTICS_DIR/summary.txt" >&2
    capture_status=1
  elif ! chmod 0600 "$DIAGNOSTICS_DIR/summary.txt"; then
    printf 'Library test diagnostic summary permissions could not be restricted: %s\n' \
      "$DIAGNOSTICS_DIR/summary.txt" >&2
    capture_status=1
  fi

  copy_failure_log "$RUNTIME_DIR/test.log" "$DIAGNOSTICS_DIR/test.log" \
    || capture_status=1
  copy_failure_log "$RUNTIME_DIR/vm-daemon.log" "$DIAGNOSTICS_DIR/vm-daemon.log" \
    || capture_status=1
  if [[ -n "$power_runtime_dir" ]]; then
    copy_failure_log "$power_runtime_dir/vm-daemon.log" \
      "$DIAGNOSTICS_DIR/power-vm-daemon.log" || capture_status=1
  fi
  for log_path in "$RUNTIME_DIR"/vm/*/qemu.log; do
    [[ -f "$log_path" ]] || continue
    machine_id=$(basename -- "$(dirname -- "$log_path")")
    destination="$DIAGNOSTICS_DIR/qemu-$machine_id.log"
    copy_failure_log "$log_path" "$destination" || capture_status=1
  done

  if [[ "$stack_touched" == 1 ]]; then
    destination="$DIAGNOSTICS_DIR/stack-ps.log"
    if ! "$VM_BINARY" --state-dir "$STATE_DIR" stack ps -f "$STACK_FILE" \
        >"$destination" 2>&1; then
      printf 'Library test stack status could not be collected; the command output was retained.\n' >&2
      printf '  artifact log: %s\n' "$destination" >&2
    fi
    if ! chmod 0600 "$destination"; then
      printf 'Library test stack-status permissions could not be restricted: %s\n' \
        "$destination" >&2
      capture_status=1
    fi
  fi

  printf 'Library test failure diagnostics retained: %s\n' "$DIAGNOSTICS_DIR" >&2
  return "$capture_status"
}
cleanup() {
  local status=$? cleanup_status=0 keep_failed=0
  trap - EXIT INT TERM
  if [[ -n "$LIBRARY_TEST_ACTIVE_SECTION" ]]; then
    library_test_section_fail "$status"
  fi
  if [[ "$status" != 0 ]]; then
    if ! library_test_task 'capture library test failure diagnostics' \
        capture_failure_diagnostics "$status"; then
      cleanup_status=1
    fi
    if ! library_test_task 'print library test QEMU failure logs' \
        print_qemu_failure_logs; then
      cleanup_status=1
    fi
  fi
  if [[ "$status" != 0 && "${VM_LIBRARY_TEST_KEEP_FAILED:-}" == 1 ]]; then
    keep_failed=1
    printf 'Retaining failed library test %s in %s; runtime logs remain in %s.\n' \
      "$TEST_KEY" "$STATE_DIR" "$RUNTIME_DIR" >&2
  fi
  if [[ "$stack_touched" == 1 && "$keep_failed" == 0 ]]; then
    if ! library_test_task 'stop and remove library test stack' \
        "$VM_BINARY" --state-dir "$STATE_DIR" stack down \
          --force --remove-orphans -f "$STACK_FILE"; then
      printf 'Library test stack cleanup failed: %s\n' "$TEST_KEY" >&2
      cleanup_status=1
    fi
  fi
  if [[ -n "$daemon_pid" ]] \
      && ! library_test_task 'stop library test daemon' \
        stop_library_test_process "$daemon_pid" 'Library test daemon'; then
    cleanup_status=1
  fi
  if [[ -n "$power_daemon_pid" ]] \
      && ! library_test_task 'stop library test power daemon' \
        stop_library_test_process "$power_daemon_pid" 'Library test power daemon'; then
    cleanup_status=1
  fi
  if [[ "$keep_failed" == 0 ]]; then
    if ! library_test_task 'remove library test runtime directory' \
        rm -rf -- "$RUNTIME_DIR"; then
      printf 'Library test runtime directory could not be removed: %s\n' \
        "$RUNTIME_DIR" >&2
      cleanup_status=1
    fi
  fi
  if [[ "$keep_failed" == 0 && -n "$power_runtime_dir" ]]; then
    if ! library_test_task 'remove library test power runtime directory' \
        rm -rf -- "$power_runtime_dir"; then
      printf 'Library test power runtime directory could not be removed: %s\n' \
        "$power_runtime_dir" >&2
      cleanup_status=1
    fi
  fi
  if [[ "$status" == 0 && "$cleanup_status" != 0 ]]; then
    status=$cleanup_status
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

wait_for_daemon_socket() {
  local pid=$1 socket_path=$2 label=$3 log_path=$4
  for _ in $(seq 1 100); do
    if [[ -S "$socket_path" ]]; then
      return
    fi
    if ! kill -0 "$pid" 2>/dev/null; then
      printf '%s exited before creating %s.\n' "$label" "$socket_path" >&2
      sed -n '1,200p' "$log_path" >&2
      return 1
    fi
    sleep 0.1
  done
  printf '%s did not create %s.\n' "$label" "$socket_path" >&2
  return 1
}

start_library_test_power_daemon() {
  local status

  if power_runtime_dir=$(mktemp -d "$runtime_parent/vm-library-power.XXXXXX"); then
    :
  else
    status=$?
    return "$status"
  fi
  case "$power_runtime_dir" in
    "$runtime_parent"/vm-library-power.*) ;;
    *)
      printf 'Refusing unsafe library test power runtime path: %s\n' \
        "$power_runtime_dir" >&2
      return 1
      ;;
  esac
  XDG_RUNTIME_DIR="$power_runtime_dir" \
    "$VM_BINARY" daemon >"$power_runtime_dir/vm-daemon.log" 2>&1 &
  power_daemon_pid=$!
  if wait_for_daemon_socket \
      "$power_daemon_pid" "$power_runtime_dir/vm/daemon.sock" \
      'Library test power daemon' "$power_runtime_dir/vm-daemon.log"; then
    return 0
  else
    status=$?
  fi
  return "$status"
}

start_library_test_daemon() {
  local status

  "$VM_BINARY" daemon --command-only >"$RUNTIME_DIR/vm-daemon.log" 2>&1 &
  daemon_pid=$!
  if wait_for_daemon_socket \
      "$daemon_pid" "$RUNTIME_DIR/vm/daemon.sock" \
      'Library test daemon' "$RUNTIME_DIR/vm-daemon.log"; then
    return 0
  else
    status=$?
  fi
  return "$status"
}

test_images=
resolve_library_test_images() {
  local status

  if test_images=$("$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" \
      test "$TEST_KEY" images); then
    return 0
  else
    status=$?
  fi
  return "$status"
}

prepare_library_test_image() {
  local image=$1 local_image reference status

  local_image="$image:latest"
  if "$VM_BINARY" --state-dir "$STATE_DIR" image layers "$local_image" >/dev/null 2>&1; then
    return 0
  fi
  if [[ "${VM_LIBRARY_TEST_PULL:-}" != 1 ]]; then
    printf 'Library test image is unavailable: %s\n' "$image" >&2
    printf 'Build it in %s or set VM_LIBRARY_TEST_PULL=1 with registry configuration.\n' \
      "$STATE_DIR" >&2
    return 1
  fi
  if reference=$(remote_library_reference "$image"); then
    :
  else
    status=$?
    return "$status"
  fi
  "$VM_BINARY" --state-dir "$STATE_DIR" image pull --tag "$local_image" "$reference"
}

validate_library_test_shell_access() {
  local listing name state image networks status checked=0

  if listing=$("$VM_BINARY" --state-dir "$STATE_DIR" stack ps -f "$STACK_FILE"); then
    :
  else
    status=$?
    return "$status"
  fi
  while read -r name state image networks; do
    [[ -n "$name" && "$name" != NAME ]] || continue
    if "$VM_BINARY" --state-dir "$STATE_DIR" shell "$name" -- true; then
      :
    else
      status=$?
      printf 'Library test machine does not accept the managed SSH identity.\n' >&2
      printf '  machine: %s\n' "$name" >&2
      return "$status"
    fi
    checked=$((checked + 1))
  done <<<"$listing"
  if (( checked == 0 )); then
    printf 'Library test stack contains no machines for managed SSH validation.\n' >&2
    return 1
  fi
}

if [[ -f "$TEST_DIR/requires-power-daemon" && ! -S "$AMBIENT_DAEMON_SOCKET" ]]; then
  library_test_task 'start library test power daemon' \
    start_library_test_power_daemon
fi
readonly power_daemon_pid power_runtime_dir

if [[ -f "$TEST_DIR/requires-power-daemon" ]]; then
  # A second command-only daemon also runs reconciliation. Sharing the power
  # daemon makes these tests exercise one scheduler, as production does, rather
  # than masking blocked work with another daemon acting on the same catalog.
  if [[ -n "$power_runtime_dir" ]]; then
    export XDG_RUNTIME_DIR="$power_runtime_dir"
  else
    export XDG_RUNTIME_DIR="$VM_LIBRARY_TEST_AMBIENT_RUNTIME_DIR"
  fi
  library_test_task 'use one daemon for BMC power and VM commands' \
    test -S "$XDG_RUNTIME_DIR/vm/daemon.sock"
else
  library_test_task 'start library test daemon' start_library_test_daemon
fi
readonly daemon_pid

library_test_task 'resolve required library test images' resolve_library_test_images
while IFS= read -r image; do
  [[ -n "$image" ]] || continue
  [[ "$image" == library/* ]] || { printf 'Invalid image for library test %s: %s\n' "$TEST_KEY" "$image" >&2; exit 1; }
  library_test_task "prepare library test image: $image" \
    prepare_library_test_image "$image"
done <<<"$test_images"

if [[ -f "$TEST_DIR/prepare.sh" ]]; then
  library_test_section_start 'prepare library test case inputs'
  # Preparation may export Packer variables consumed by a case-owned image.
  # shellcheck source=/dev/null
  . "$TEST_DIR/prepare.sh"
  library_test_section_pass
fi

library_test_task 'validate library test stack' \
  "$VM_BINARY" --state-dir "$STATE_DIR" stack validate -f "$STACK_FILE"
stack_touched=1
library_test_task 'build and start library test stack' \
  "$VM_BINARY" --state-dir "$STATE_DIR" stack up --build -f "$STACK_FILE"
library_test_task 'validate managed SSH access for every library test machine' \
  validate_library_test_shell_access

if bash "$TEST_SCRIPT" 2>&1 | tee "$RUNTIME_DIR/test.log"; then
  :
else
  test_pipeline_status=("${PIPESTATUS[@]}")
  if [[ "${test_pipeline_status[1]}" != 0 ]]; then
    printf 'Library test output log could not be written: %s\n' \
      "$RUNTIME_DIR/test.log" >&2
    if [[ "${test_pipeline_status[0]}" == 0 ]]; then
      exit "${test_pipeline_status[1]}"
    fi
  fi
  exit "${test_pipeline_status[0]}"
fi
printf 'Library test %s passed.\n' "$TEST_KEY"

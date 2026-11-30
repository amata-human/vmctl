#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
: "${VM_INTEGRATION_VM_BINARY:?VM_INTEGRATION_VM_BINARY is required}"
readonly VM_BINARY="$VM_INTEGRATION_VM_BINARY"
readonly GUEST_RELEASE_DIR="/home/vm/release-candidate"
readonly GUEST_STACK="/home/vm/integration/tests/release-install/workload.yaml"
readonly RUNTIME_STATE="/home/vm/integration/.state/release-install/runtime"
readonly SOURCE_REVISION="${VM_INTEGRATION_SOURCE_REVISION:-unknown}"

outer_vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

candidate_vm() {
  outer_vm shell candidate -- /usr/local/bin/vm \
    --state-dir "$RUNTIME_STATE" "$@"
}

fail() {
  printf 'release-install: %s\n' "$1" >&2
  exit 1
}

json_number() {
  local payload=$1
  local field=$2
  local value
  value=$(sed -n "s/^[[:space:]]*\"${field}\": \([0-9][0-9]*\).*/\1/p" <<<"$payload")
  if [[ -z "$value" || "$value" == *$'\n'* || "$value" == 0 ]]; then
    printf 'release-install: JSON field %s is not one nonzero number:\n%s\n' \
      "$field" "$payload" >&2
    exit 1
  fi
  printf '%s\n' "$value"
}

json_string() {
  local payload=$1
  local field=$2
  local value
  value=$(sed -n "s/^[[:space:]]*\"${field}\": \"\([^\"]*\)\".*/\1/p" <<<"$payload")
  if [[ -z "$value" || "$value" == *$'\n'* ]]; then
    printf 'release-install: JSON field %s is not one nonempty string:\n%s\n' \
      "$field" "$payload" >&2
    exit 1
  fi
  printf '%s\n' "$value"
}

machine_identity() {
  local inspect
  local pid
  local start_time
  local host_boot
  inspect=$(candidate_vm inspect workload)
  if grep -Fq 'supervisor_unit' <<<"$inspect"; then
    fail 'workload unexpectedly exposes a systemd runtime supervisor'
  fi
  pid=$(json_number "$inspect" pid)
  start_time=$(json_number "$inspect" process_start_time)
  host_boot=$(json_string "$inspect" host_boot_id)
  printf '%s %s %s\n' "$pid" "$start_time" "$host_boot"
}

network_identity() {
  local inspect
  local pid
  local start_time
  local host_boot
  inspect=$(candidate_vm network inspect --format json default)
  if grep -Fq 'supervisor_unit' <<<"$inspect"; then
    fail 'default network unexpectedly exposes a systemd runtime supervisor'
  fi
  pid=$(json_number "$inspect" namespace_pid)
  start_time=$(json_number "$inspect" namespace_process_start_time)
  host_boot=$(json_string "$inspect" namespace_host_boot_id)
  printf '%s %s %s\n' "$pid" "$start_time" "$host_boot"
}

assert_process() {
  local pid=$1
  local marker=$2
  local resource=$3
  outer_vm shell candidate -- sh -ceu '
    pid=$1
    marker=$2
    kill -0 "$pid"
    tr "\000" " " < "/proc/$pid/cmdline" | grep -Fq -- "$marker"
    if grep -Eq "vm-(machine|network)-.*[.]scope" "/proc/$pid/cgroup"; then
      echo "runtime process is still owned by a per-resource systemd scope" >&2
      exit 1
    fi
  ' -- "$pid" "$marker" || fail "$resource process $pid is not the expected direct runtime"
}

wait_for_pid_exit() {
  local pid=$1
  local resource=$2
  for _ in $(seq 1 30); do
    if ! outer_vm shell candidate -- kill -0 "$pid" >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  fail "$resource process $pid remained active"
}

assert_workload_stopped() {
  local inspect
  inspect=$(candidate_vm inspect workload)
  if ! grep -Fq '"state": "stopped"' <<<"$inspect"; then
    printf 'release-install workload did not stop:\n%s\n' "$inspect" >&2
    exit 1
  fi
}

wait_for_workload() {
  for _ in $(seq 1 90); do
    if candidate_vm shell workload -- true >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  fail 'workload did not become reachable'
}

wait_for_candidate() {
  for _ in $(seq 1 90); do
    if outer_vm shell candidate -- true >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  fail 'candidate did not become reachable after restart'
}

wait_for_daemon() {
  for _ in $(seq 1 60); do
    if outer_vm shell candidate -- \
      systemctl --user is-active --quiet vm-daemon.service; then
      return 0
    fi
    sleep 2
  done
  fail 'candidate user daemon did not become active'
}

assert_runtime_preserved() {
  local expected_machine_pid=$1
  local expected_machine_start=$2
  local expected_machine_boot=$3
  local expected_network_pid=$4
  local expected_network_start=$5
  local expected_network_boot=$6
  local machine_pid machine_start machine_boot
  local network_pid network_start network_boot

  read -r machine_pid machine_start machine_boot < <(machine_identity)
  read -r network_pid network_start network_boot < <(network_identity)
  if [[ "$machine_pid $machine_start $machine_boot" != \
    "$expected_machine_pid $expected_machine_start $expected_machine_boot" ]]; then
    fail 'workload process identity changed across daemon replacement'
  fi
  if [[ "$network_pid $network_start $network_boot" != \
    "$expected_network_pid $expected_network_start $expected_network_boot" ]]; then
    fail 'default network process identity changed across daemon replacement'
  fi
  assert_process "$machine_pid" qemu-system- workload
  assert_process "$network_pid" '_network-anchor' 'default network'
  candidate_vm shell workload -- true
}

start_dangling_worker() {
  outer_vm shell candidate -- sh -ceu '
    state_dir=$1
    setsid /usr/local/bin/vm --state-dir "$state_dir" \
      shell workload -- sleep 300 </dev/null >/tmp/vm-worker-client.log 2>&1 &
    for unused in $(seq 1 100); do
      for directory in /proc/[0-9]*; do
        environment=$(tr "\000" "\n" < "$directory/environ" 2>/dev/null || true)
        case "$environment" in
          *"VM_DAEMON_CHILD=1"*) ;;
          *) continue ;;
        esac
        command=$(tr "\000" " " < "$directory/cmdline" 2>/dev/null || true)
        case "$command" in
          *" shell workload -- sleep 300"*)
            pid=$(basename "$directory")
            if test -f "/run/user/$(id -u)/vm/workers/$pid.json"; then
              printf "%s\n" "$pid"
              exit 0
            fi
            ;;
        esac
      done
      sleep 0.05
    done
    exit 1
  ' -- "$RUNTIME_STATE"
}

release_version=$(outer_vm shell candidate -- sh -ceu '
  cd "$1"
  set -- vm-*-linux-amd64.tar.gz
  test "$#" -eq 1
  version=${1#vm-}
  printf "%s\n" "${version%-linux-amd64.tar.gz}"
' -- "$GUEST_RELEASE_DIR")
release_revision=$SOURCE_REVISION
if [[ ! "$release_revision" =~ ^[0-9a-f]{7,64}$ ]]; then
  release_revision="1111111111111111111111111111111111111111"
fi
version_json=$(outer_vm shell candidate -- /usr/local/bin/vm version --format json)
case "$version_json" in
  *"\"version\":\"$release_version\""*"\"revision\":\"$release_revision\""*"\"dirty\":false"*) ;;
  *)
    printf 'installed release has unexpected provenance: %s\n' "$version_json" >&2
    exit 1
    ;;
esac
wait_for_daemon
candidate_vm stack ps -f "$GUEST_STACK"
candidate_vm shell workload -- sh -ceu '
  test -f /run/vm-release-install-ready
  test "$(cat /etc/machine-id)"
  cloud-init status --wait >/dev/null
'

read -r machine_pid machine_start machine_boot < <(machine_identity)
read -r network_pid network_start network_boot < <(network_identity)
assert_runtime_preserved "$machine_pid" "$machine_start" "$machine_boot" \
  "$network_pid" "$network_start" "$network_boot"

outer_vm shell candidate -- systemctl --user restart vm-daemon.service
wait_for_daemon
assert_runtime_preserved "$machine_pid" "$machine_start" "$machine_boot" \
  "$network_pid" "$network_start" "$network_boot"

dangling_worker=$(start_dangling_worker)
outer_vm shell candidate -- \
  systemctl --user kill --kill-who=main --signal=KILL vm-daemon.service
wait_for_daemon
wait_for_pid_exit "$dangling_worker" 'dangling command worker'
assert_runtime_preserved "$machine_pid" "$machine_start" "$machine_boot" \
  "$network_pid" "$network_start" "$network_boot"

outer_vm shell candidate -- /usr/local/bin/vm setup --uninstall
if outer_vm shell candidate -- systemctl --user is-active --quiet vm-daemon.service; then
  fail 'user daemon remained active after uninstall'
fi
assert_process "$machine_pid" qemu-system- workload
assert_process "$network_pid" '_network-anchor' 'default network'
outer_vm shell candidate -- /usr/local/bin/vm setup
wait_for_daemon
assert_runtime_preserved "$machine_pid" "$machine_start" "$machine_boot" \
  "$network_pid" "$network_start" "$network_boot"

candidate_vm kill workload
assert_workload_stopped
wait_for_pid_exit "$machine_pid" workload
wait_for_pid_exit "$network_pid" 'default network'

candidate_vm start workload
wait_for_workload
read -r machine_pid machine_start machine_boot < <(machine_identity)
read -r network_pid network_start network_boot < <(network_identity)
assert_runtime_preserved "$machine_pid" "$machine_start" "$machine_boot" \
  "$network_pid" "$network_start" "$network_boot"

outer_vm shell candidate -- sh -ceu '
  test "$(loginctl show-user "$(id -un)" --property=Linger --value)" = yes
'
sleep 5
assert_runtime_preserved "$machine_pid" "$machine_start" "$machine_boot" \
  "$network_pid" "$network_start" "$network_boot"

outer_vm shell candidate -- sudo systemd-run \
  --quiet --collect --on-active=2s --unit=vm-integration-terminate-vm \
  /usr/bin/loginctl terminate-user vm
wait_for_daemon
wait_for_pid_exit "$machine_pid" workload
wait_for_pid_exit "$network_pid" 'default network'
assert_workload_stopped

candidate_vm start workload
wait_for_workload
read -r machine_pid machine_start machine_boot < <(machine_identity)
read -r network_pid network_start network_boot < <(network_identity)
assert_runtime_preserved "$machine_pid" "$machine_start" "$machine_boot" \
  "$network_pid" "$network_start" "$network_boot"

outer_vm kill candidate
outer_stopped=$(outer_vm inspect candidate)
if ! grep -Fq '"state": "stopped"' <<<"$outer_stopped"; then
  printf 'release-install candidate did not stop:\n%s\n' "$outer_stopped" >&2
  exit 1
fi
outer_vm start candidate
wait_for_candidate
wait_for_daemon
assert_workload_stopped

candidate_vm start workload
wait_for_workload
read -r machine_pid machine_start machine_boot < <(machine_identity)
read -r network_pid network_start network_boot < <(network_identity)
assert_runtime_preserved "$machine_pid" "$machine_start" "$machine_boot" \
  "$network_pid" "$network_start" "$network_boot"

printf '%s\n' \
  'release-install: direct QEMU and network runtimes survived daemon replacement, stale workers were pruned, and host teardown required an explicit restart.'

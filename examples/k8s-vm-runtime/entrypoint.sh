#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly state_dir=${VM_STATE_DIR:-/var/lib/vm}
readonly stack_file=${VM_STACK_FILE:-/home/vm/examples/k8s-vm-runtime/vm.yaml}
readonly runtime_dir=${XDG_RUNTIME_DIR:-/run/vm-runtime}
readonly build_marker=$state_dir/.k8s-vm-runtime-stack-built
readonly state_lock=$state_dir/.k8s-vm-runtime.lock

device_groups=1000
for device in /dev/kvm /dev/vhost-vsock /dev/net/tun; do
  [[ -e "$device" ]] || continue
  group=$(stat -c '%g' "$device")
  case ",$device_groups," in
    *",$group,"*) ;;
    *) device_groups+=",$group" ;;
  esac
done

as_owner() {
  setpriv \
    --reuid=1000 --regid=1000 --groups "$device_groups" \
    env HOME=/home/vm \
      XDG_CONFIG_HOME=/home/vm/.config \
      XDG_RUNTIME_DIR="$runtime_dir" \
      "$@"
}

as_network_owner() {
  setpriv \
    --reuid=1000 --regid=1000 --groups "$device_groups" \
    --inh-caps=+net_admin --ambient-caps=+net_admin \
    env HOME=/home/vm \
      XDG_CONFIG_HOME=/home/vm/.config \
      XDG_RUNTIME_DIR="$runtime_dir" \
      "$@"
}

wait_for_interface() {
  local interface=$1
  for _ in $(seq 1 300); do
    if ip link show dev "$interface" >/dev/null 2>&1; then
      return
    fi
    sleep 0.1
  done
  printf 'CNI did not create required interface %s\n' "$interface" >&2
  return 1
}

daemon_pid=
stack_pid=
stop_runtime() {
  local status=$? stop_status=0
  trap - EXIT INT TERM
  rm -f "$runtime_dir/ready"
  if [[ -n "$stack_pid" ]] && kill -0 "$stack_pid" 2>/dev/null; then
    kill "$stack_pid" 2>/dev/null || true
    wait "$stack_pid" 2>/dev/null || true
  fi
  if [[ -n "$daemon_pid" ]] && kill -0 "$daemon_pid" 2>/dev/null; then
    as_owner vm --state-dir "$state_dir" stack stop -f "$stack_file" \
      || stop_status=$?
    kill "$daemon_pid" 2>/dev/null || true
    wait "$daemon_pid" 2>/dev/null || true
  fi
  if [[ "$status" == 0 && "$stop_status" != 0 ]]; then
    status=$stop_status
  fi
  exit "$status"
}
trap stop_runtime EXIT INT TERM

wait_for_interface admin-uplink
wait_for_interface fabric-uplink

install -d -o 1000 -g 1000 -m 0700 "$state_dir" "$runtime_dir"
exec 9>"$state_lock"
chown 1000:1000 "$state_lock"
chmod 0600 "$state_lock"
flock --exclusive 9 &
stack_pid=$!
wait "$stack_pid"
stack_pid=

as_network_owner vm daemon &
daemon_pid=$!

socket_path=$runtime_dir/vm/daemon.sock
for _ in $(seq 1 300); do
  if [[ -S "$socket_path" ]]; then
    break
  fi
  if ! kill -0 "$daemon_pid" 2>/dev/null; then
    printf 'vm daemon exited before creating %s\n' "$socket_path" >&2
    exit 1
  fi
  sleep 0.1
done
if [[ ! -S "$socket_path" ]]; then
  printf 'vm daemon did not create %s\n' "$socket_path" >&2
  exit 1
fi

if [[ ! -f "$build_marker" ]]; then
  as_owner vm --state-dir "$state_dir" stack build -f "$stack_file" &
  stack_pid=$!
  wait "$stack_pid"
  stack_pid=
  as_owner install -m 0600 /dev/null "$build_marker"
fi

as_owner vm --state-dir "$state_dir" stack up -f "$stack_file" &
stack_pid=$!
wait "$stack_pid"
stack_pid=
install -o 1000 -g 1000 -m 0600 /dev/null "$runtime_dir/ready"

wait "$daemon_pid"

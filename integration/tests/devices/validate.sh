#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
# shellcheck source=common.sh
. "$(dirname -- "${BASH_SOURCE[0]}")/common.sh"

probe_layout=single
receiver_pids=()
finish_receivers() {
  local status=0 pid
  for pid in "${receiver_pids[@]}"; do
    if ! wait "$pid"; then
      echo 'Guest interrupt receiver failed.' >&2
      status=1
    fi
  done
  receiver_pids=()
  return "$status"
}
cleanup_receivers() {
  local status=$?
  trap - EXIT
  # Each probe has its own deadline. Reap clients before stack cleanup.
  finish_receivers || status=1
  exit "$status"
}
trap cleanup_receivers EXIT

prepare_guest() {
  local state=$1 machine=$2 count=${3:-1} index
  vm_for "$state" cp "$VM_INTEGRATION_STATE_DIR/doorbell-check" "$machine:/tmp/doorbell-check"
  vm_for "$state" cp "$TEST_DIR/guest.sh" "$machine:/tmp/doorbell-guest.sh"
  for ((index = 0; index < count; index++)); do
    vm_for "$state" shell "$machine" -- sudo bash /tmp/doorbell-guest.sh prepare "$index" "$count" "$probe_layout"
  done
  vm_for "$state" inspect "$machine" | python3 -c '
import glob, json, os, sys
machine = json.load(sys.stdin)
for path in glob.glob(os.path.join(os.path.dirname(machine["runtime"]["pid_file"]), "device-*.json")):
    raise SystemExit("private device launch file was not removed: " + path)
print("private device launch material removed")
'
}

start_receiver() {
  local state=$1 machine=$2 index=${3:-0} count=${4:-1} ready=false pid
  local marker="/tmp/doorbell-ready-$index"
  vm_for "$state" shell "$machine" -- sudo rm -f "$marker"
  vm_for "$state" shell "$machine" -- sudo bash /tmp/doorbell-guest.sh receive "$index" "$count" "$probe_layout" &
  pid=$!
  receiver_pids+=("$pid")
  for ((attempt = 0; attempt < 40; attempt++)); do
    if vm_for "$state" shell "$machine" -- test -f "$marker"; then
      ready=true
      break
    fi
    if ! kill -0 "$pid" 2>/dev/null; then break; fi
    sleep 0.25
  done
  [[ $ready == true ]] || { echo 'Guest interrupt receiver did not become ready.' >&2; return 1; }
}

send_receive() {
  local sender_state=$1 sender=$2 receiver_state=$3 receiver=$4
  local sender_index=${5:-0} receiver_index=${6:-0} sender_count=${7:-1} receiver_count=${8:-1}
  start_receiver "$receiver_state" "$receiver" "$receiver_index" "$receiver_count"
  vm_for "$sender_state" shell "$sender" -- sudo bash /tmp/doorbell-guest.sh send "$sender_index" "$sender_count" "$probe_layout"
  finish_receivers
}

exercise() {
  local left=$1 right=$2
  prepare_guest "$left" simple-left
  prepare_guest "$right" simple-right
  # Two rounds prove acknowledgement allows a subsequent interrupt.
  for round in 1 2; do
    echo "Bidirectional interrupt round $round"
    send_receive "$left" simple-left "$right" simple-right
    send_receive "$right" simple-right "$left" simple-left
  done
}

restart_and_exercise() {
  local left=$1 left_stack=$2 right=$3 right_stack=$4 before_left before_right
  before_left=$(vm_for "$left" device inspect "$DEVICE_NAME")
  before_right=$(vm_for "$right" device inspect "$DEVICE_NAME")
  vm_for "$left" stack stop -f "$left_stack"
  if [[ $left != "$right" ]]; then vm_for "$right" stack stop -f "$right_stack"; fi
  vm_for "$left" stack up -f "$left_stack"
  if [[ $left != "$right" ]]; then vm_for "$right" stack up -f "$right_stack"; fi
  [[ $before_left == "$(vm_for "$left" device inspect "$DEVICE_NAME")" ]] || {
    echo 'Left device identity changed across restart.' >&2; return 1;
  }
  [[ $before_right == "$(vm_for "$right" device inspect "$DEVICE_NAME")" ]] || {
    echo 'Right device identity changed across restart.' >&2; return 1;
  }
  exercise "$left" "$right"
}

multiple_pair() {
  local index=$1 peer=$2 idle_index=$3 idle_peer=$4
  send_receive "$LOCAL_STATE" multiple-host "$LOCAL_STATE" "$peer" "$index" 0 2 1
  vm_for "$LOCAL_STATE" shell multiple-host -- sudo bash /tmp/doorbell-guest.sh quiet "$idle_index" 2
  vm_for "$LOCAL_STATE" shell "$idle_peer" -- sudo bash /tmp/doorbell-guest.sh quiet
  send_receive "$LOCAL_STATE" "$peer" "$LOCAL_STATE" multiple-host 0 "$index" 1 2
  vm_for "$LOCAL_STATE" shell multiple-host -- sudo bash /tmp/doorbell-guest.sh quiet "$idle_index" 2
  vm_for "$LOCAL_STATE" shell "$idle_peer" -- sudo bash /tmp/doorbell-guest.sh quiet
}

exercise_multiple() {
  vm_for "$LOCAL_STATE" shell multiple-host -- sh -ceu '
    for address in 0000:01:00.0 0000:20:05.0; do
      path=/sys/bus/pci/devices/$address
      test "$(cat "$path/vendor")" = 0x1234
      test "$(cat "$path/device")" = 0x11f0
    done
  '
  prepare_guest "$LOCAL_STATE" multiple-host 2
  prepare_guest "$LOCAL_STATE" multiple-first
  prepare_guest "$LOCAL_STATE" multiple-second
  for round in 1 2; do
    echo "Independent pairs interrupt round $round"
    multiple_pair 0 multiple-first 1 multiple-second
    multiple_pair 1 multiple-second 0 multiple-first
  done
}

echo 'Testing local device pairing'
exercise "$LOCAL_STATE" "$LOCAL_STATE"
restart_and_exercise "$LOCAL_STATE" "$LOCAL_STACK" "$LOCAL_STATE" "$LOCAL_STACK"
vm_for "$LOCAL_STATE" stack down --force -f "$LOCAL_STACK"

echo 'Testing two independent native devices in one VM'
vm_for "$LOCAL_STATE" stack up -f "$MULTIPLE_STACK"
exercise_multiple
before_first=$(vm_for "$LOCAL_STATE" device inspect integration-multiple-devices/first)
before_second=$(vm_for "$LOCAL_STATE" device inspect integration-multiple-devices/second)
vm_for "$LOCAL_STATE" stack stop -f "$MULTIPLE_STACK"
vm_for "$LOCAL_STATE" stack up -f "$MULTIPLE_STACK"
[[ $before_first == "$(vm_for "$LOCAL_STATE" device inspect integration-multiple-devices/first)" ]] || {
  echo 'First device identity changed across restart.' >&2; exit 1;
}
[[ $before_second == "$(vm_for "$LOCAL_STATE" device inspect integration-multiple-devices/second)" ]] || {
  echo 'Second device identity changed across restart.' >&2; exit 1;
}
exercise_multiple
# Disconnect one pair while the other remains active, then reconnect it.
vm_for "$LOCAL_STATE" stop multiple-first
send_receive "$LOCAL_STATE" multiple-host "$LOCAL_STATE" multiple-second 1 0 2 1
send_receive "$LOCAL_STATE" multiple-second "$LOCAL_STATE" multiple-host 0 1 1 2
vm_for "$LOCAL_STATE" stack up -f "$MULTIPLE_STACK"
exercise_multiple
vm_for "$LOCAL_STATE" stack down --force -f "$MULTIPLE_STACK"

echo 'Testing one logical device across a host and two DPU attachments'
vm_for "$LOCAL_STATE" stack up -f "$MEMBERSHIP_STACK"
# shellcheck source=membership.sh
. "$TEST_DIR/membership.sh"
exercise_membership
before_membership=$(vm_for "$LOCAL_STATE" device inspect integration-device-membership/link)
vm_for "$LOCAL_STATE" stack stop -f "$MEMBERSHIP_STACK"
vm_for "$LOCAL_STATE" stack up -f "$MEMBERSHIP_STACK"
[[ $before_membership == "$(vm_for "$LOCAL_STATE" device inspect integration-device-membership/link)" ]] || {
  echo 'Device membership changed across restart.' >&2; exit 1;
}
exercise_membership
vm_for "$LOCAL_STATE" stop membership-host
for index in 0 1; do
  vm_for "$LOCAL_STATE" shell membership-dpu -- sudo bash /tmp/doorbell-guest.sh wait-one "$index" 2
done
send_receive "$LOCAL_STATE" membership-dpu "$LOCAL_STATE" membership-dpu 0 1 2 2
send_receive "$LOCAL_STATE" membership-dpu "$LOCAL_STATE" membership-dpu 1 0 2 2
vm_for "$LOCAL_STATE" stack up -f "$MEMBERSHIP_STACK"
exercise_membership
bash "$TEST_DIR/dma.sh"
vm_for "$LOCAL_STATE" stack down --force -f "$MEMBERSHIP_STACK"
echo 'THREE_PORT_MEMBERSHIP_PASSED'

bash "$TEST_DIR/vpd.sh"

# Independent catalogs on one host exercise the public pairing handshake and
# actual native TCP/TLS path. They do not test physical-host routing/firewalls.
for state in "$LEFT_STATE" "$RIGHT_STATE"; do
  vm_for "$LOCAL_STATE" image export --output - "$IMAGE_TAG" |
    vm_for "$state" image import --tag "$IMAGE_TAG" -
done
vm_for "$LEFT_STATE" stack build -f "$LEFT_STACK"
vm_for "$RIGHT_STATE" stack build -f "$RIGHT_STACK"
address="127.0.0.1:${VM_INTEGRATION_DEVICE_PORT:-27444}"
offer=$(vm_for "$LEFT_STATE" device pair offer --listen "$address" --advertise "$address" "$DEVICE_NAME:left")
response=$(vm_for "$RIGHT_STATE" device pair accept "$DEVICE_NAME:right" "$offer")
vm_for "$LEFT_STATE" device pair complete "$DEVICE_NAME:left" "$response"
vm_for "$LEFT_STATE" stack up -f "$LEFT_STACK"
vm_for "$RIGHT_STATE" stack up -f "$RIGHT_STACK"
echo 'Testing TCP device pairing'
exercise "$LEFT_STATE" "$RIGHT_STATE"
restart_and_exercise "$LEFT_STATE" "$LEFT_STACK" "$RIGHT_STATE" "$RIGHT_STACK"

# Setup-generated split-BAR attachments preserve their interface after restart.
probe_layout=regions
vm_for "$LOCAL_STATE" stack up -f "$REGIONS_STACK"
exercise "$LOCAL_STATE" "$LOCAL_STATE"
restart_and_exercise "$LOCAL_STATE" "$REGIONS_STACK" "$LOCAL_STATE" "$REGIONS_STACK"
vm_for "$LOCAL_STATE" stack down --force -f "$REGIONS_STACK"
echo 'SIMPLE_DEVICE_ACCEPTANCE_PASSED'

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
here=$(cd -- "$(dirname -- "$0")" && pwd)
: "${VM_CHECKPOINT_TEST_OUTPUT:?Set VM_CHECKPOINT_TEST_OUTPUT to a new private evidence directory}"
mkdir -m 0700 "$VM_CHECKPOINT_TEST_OUTPUT"
cleanup(){
 result=$?
 trap - EXIT
 vm stack down --force checkpoint-sriov || result=1
 exit "$result"
}
trap cleanup EXIT
vm devices build "$here/device" --tag localhost/checkpoint-sriov:test
vm stack up -f "$here/stack.yaml"
vm shell checkpoint-sriov-node -- sudo python3 - program < "$here/program.py"
vm shell checkpoint-sriov-node -- cat /proc/sys/kernel/random/boot_id > "$VM_CHECKPOINT_TEST_OUTPUT/boot-before.txt"
vm shell checkpoint-sriov-node -- sh -ceu 'printf "sriov-checkpoint-proof\n" > /dev/shm/checkpoint-proof'
vm stack snapshot checkpoint-sriov --output "$VM_CHECKPOINT_TEST_OUTPUT/snapshot" --insecure
vm stack down --force checkpoint-sriov
vm stack restore "$VM_CHECKPOINT_TEST_OUTPUT/snapshot"
deadline=$((SECONDS+90))
until vm shell checkpoint-sriov-node -- true >/dev/null 2>&1; do
 ((SECONDS<deadline)) || { echo 'restored guest SSH did not reconnect' >&2; exit 1; }
 sleep 1
done
vm shell checkpoint-sriov-node -- cat /proc/sys/kernel/random/boot_id > "$VM_CHECKPOINT_TEST_OUTPUT/boot-after.txt"
cmp "$VM_CHECKPOINT_TEST_OUTPUT/boot-before.txt" "$VM_CHECKPOINT_TEST_OUTPUT/boot-after.txt"
vm shell checkpoint-sriov-node -- sh -ceu 'test "$(cat /dev/shm/checkpoint-proof)" = sriov-checkpoint-proof'
vm shell checkpoint-sriov-node -- sudo python3 - check < "$here/program.py"
echo 'PASS: active native VFs restored with guest RAM and per-function model state'

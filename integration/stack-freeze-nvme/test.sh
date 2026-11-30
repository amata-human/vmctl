#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
here=$(cd -- "$(dirname -- "$0")" && pwd)
: "${VM_CHECKPOINT_TEST_OUTPUT:?Set a new private evidence directory}"
umask 077
mkdir -m 0700 "$VM_CHECKPOINT_TEST_OUTPUT"
out=$(cd -- "$VM_CHECKPOINT_TEST_OUTPUT" && pwd)
cleanup(){ result=$?; trap - EXIT; vm stack down --force checkpoint-nvme || result=1; exit "$result"; }
trap cleanup EXIT
vm devices build "$here/device" --tag localhost/checkpoint-nvme:test
vm stack -f "$here/vm.yaml" up
vm cp "$here/guest.py" checkpoint-nvme-node:/tmp/checkpoint-nvme.py
vm shell checkpoint-nvme-node -- sudo sh -c 'nohup python3 /tmp/checkpoint-nvme.py serve > /tmp/checkpoint-nvme-worker.log 2>&1 < /dev/null &'
vm shell checkpoint-nvme-node -- sudo python3 -c 'import pathlib,time
for _ in range(200):
 if pathlib.Path("/run/vmctl-nvme-checkpoint.sock").exists():break
 time.sleep(.1)
else:raise SystemExit(pathlib.Path("/tmp/checkpoint-nvme-worker.log").read_text())'
vm shell checkpoint-nvme-node -- sudo python3 /tmp/checkpoint-nvme.py check > "$out/before.json"
baseline=$(cat "$out/before.json")
if [[ ${VM_CHECKPOINT_EXPECT_REJECTION:-0} == 1 ]];then
 if vm stack snapshot checkpoint-nvme --output "$out/snapshot" --insecure > "$out/capture.log" 2>&1;then
  printf 'Expected the old NVMe migration limitation, but capture succeeded\n' >&2;exit 1
 fi
 cat "$out/capture.log"
 rg -q "non-migratable device.*nvme" "$out/capture.log"
 printf 'REPRODUCED: NVMe controller rejects running execution capture\n'
 exit 0
fi
vm stack snapshot checkpoint-nvme --output "$out/snapshot" --insecure
vm unpause checkpoint-nvme-node
vm shell checkpoint-nvme-node -- sudo python3 /tmp/checkpoint-nvme.py check "$baseline" > "$out/source-resumed.json"
vm stack down --force checkpoint-nvme
vm stack restore "$out/snapshot"
deadline=$((SECONDS+90))
until vm shell checkpoint-nvme-node -- true >/dev/null 2>&1;do
 ((SECONDS<deadline)) || { printf 'Restored guest SSH did not reconnect\n' >&2;exit 1; }
 sleep 1
done
vm shell checkpoint-nvme-node -- sudo python3 /tmp/checkpoint-nvme.py check "$baseline" > "$out/restored.json"
printf 'PASS: NVMe root I/O, live process state, RAM marker and boot ID survive capture, source resume and restore\n'

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
here=$(cd -- "$(dirname -- "$0")" && pwd)
: "${VM_CHECKPOINT_TEST_OUTPUT:?Set a new private evidence directory}"
umask 077
mkdir -m 0700 "$VM_CHECKPOINT_TEST_OUTPUT"
cleanup(){ result=$?; trap - EXIT; vm stack down --force checkpoint-media || result=1; exit "$result"; }
trap cleanup EXIT
vm stack up -f "$here/vm.yaml"
vm shell checkpoint-media-bmc -- python3 - program < "$here/bmc.py" > "$VM_CHECKPOINT_TEST_OUTPUT/media-before.json"
# Managed insert updates next-boot hardware intent; restart through vm so both
# media are attached to QEMU before we capture its running execution state.
vm restart --force checkpoint-media-node
wait_guest(){
 deadline=$((SECONDS+120))
 until vm shell "$1" -- true >/dev/null 2>&1; do
  ((SECONDS<deadline)) || { echo "SSH did not reconnect: $1" >&2;return 1; }
  sleep 1
 done
}
wait_guest checkpoint-media-node
bmc=$(vm inspect checkpoint-media-bmc | python3 -c 'import json,sys;print(json.load(sys.stdin)["id"])')
node=$(vm inspect checkpoint-media-node | python3 -c 'import json,sys;print(json.load(sys.stdin)["id"])')
vm shell checkpoint-media-node -- sudo python3 - program "$bmc" "$node" < "$here/guest.py"
# Same IDs with changed slots must be rejected before freezing the guests.
vm shell checkpoint-media-bmc -- python3 - reverse < "$here/bmc.py" > /dev/null
if vm stack snapshot checkpoint-media --output "$VM_CHECKPOINT_TEST_OUTPUT/rejected" --insecure > "$VM_CHECKPOINT_TEST_OUTPUT/rejected.log" 2>&1; then
 echo 'checkpoint accepted reordered media' >&2
 exit 1
fi
rg -q 'checkpoint media differs from the running launch' "$VM_CHECKPOINT_TEST_OUTPUT/rejected.log"
test ! -e "$VM_CHECKPOINT_TEST_OUTPUT/rejected"
vm shell checkpoint-media-node -- true
vm shell checkpoint-media-bmc -- python3 - original < "$here/bmc.py" > /dev/null
vm stack snapshot checkpoint-media --output "$VM_CHECKPOINT_TEST_OUTPUT/snapshot" --insecure
vm unpause checkpoint-media-node
vm unpause checkpoint-media-bmc
vm shell checkpoint-media-node -- sudo python3 - check < "$here/guest.py"
vm stack down --force checkpoint-media
vm stack restore "$VM_CHECKPOINT_TEST_OUTPUT/snapshot"
wait_guest checkpoint-media-node
wait_guest checkpoint-media-bmc
vm shell checkpoint-media-node -- sudo python3 - check < "$here/guest.py"
vm shell checkpoint-media-bmc -- python3 - check < "$here/bmc.py" > "$VM_CHECKPOINT_TEST_OUTPUT/media-after.json"
python3 - "$VM_CHECKPOINT_TEST_OUTPUT" <<'PYTEST'
import json,pathlib,sys
p=pathlib.Path(sys.argv[1])
expected=json.loads((p/'media-before.json').read_text())
actual=json.loads((p/'media-after.json').read_text())
assert len(expected)==3 and sum(v['inserted'] for v in expected)==2
assert sorted(actual,key=lambda v:v['id'])==sorted(expected,key=lambda v:v['id'])
print('PASS: BMC catalog, hashes and inserted/ejected media identities retained after restore')
PYTEST

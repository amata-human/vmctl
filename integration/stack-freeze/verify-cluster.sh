#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
: "${VM_BIN:?set VM_BIN to the vm under test}"
: "${VM_STATE:?set VM_STATE to the isolated state directory}"
work=${FREEZE_WORK:-$HOME/freeze-test}
vm() { "$VM_BIN" --state-dir "$VM_STATE" "$@"; }
for node in freeze-control freeze-worker-a freeze-worker-b; do
  vm shell "$node" -- cat /proc/sys/kernel/random/boot_id > "$work/$node.boot-after"
  cmp "$work/$node.boot-before" "$work/$node.boot-after"
  vm shell "$node" -- sh -ceu 'test "$(cat /dev/shm/freeze-marker)" = execution-memory-survives; test "$(cat "$HOME/freeze-marker")" = disk-survives'
  echo "$node: kernel boot ID, RAM marker and disk marker preserved"
  vm shell "$node" -- sudo bash -s -- verify < "$(dirname "$0")/tpm-markers.sh"
done
vm shell freeze-control -- sudo k3s kubectl wait nodes --all --for=condition=Ready --timeout=300s
vm shell freeze-control -- sudo k3s kubectl rollout status daemonset/freeze-http --timeout=300s
vm shell freeze-control -- sudo k3s kubectl get nodes -o json > "$work/nodes-after.json"
vm shell freeze-control -- sudo k3s kubectl get configmap freeze-marker -o json > "$work/configmap-after.json"
python3 - "$work" <<'PY'
import json, pathlib, sys
root=pathlib.Path(sys.argv[1])
def read(name): return json.loads((root/name).read_text())
def identities(doc): return {n['metadata']['name']:n['metadata']['uid'] for n in doc['items']}
a,b=read('nodes-before.json'),read('nodes-after.json')
assert len(b['items']) == 3 and identities(a)==identities(b), 'node identities changed'
a,b=read('configmap-before.json'),read('configmap-after.json')
assert a['metadata']['uid']==b['metadata']['uid'] and a['data']==b['data'], 'cluster datastore changed'
print('Node UIDs and ConfigMap UID/data preserved')
PY
service_ip=$(vm shell freeze-control -- sudo k3s kubectl get service freeze-http -o 'jsonpath={.spec.clusterIP}')
for node in freeze-control freeze-worker-a freeze-worker-b; do
  vm shell "$node" -- curl --retry 10 --retry-all-errors --max-time 10 -fsS "http://$service_ip/" | grep -Fx resumed-cluster
  echo "$node: new HTTP connection through the Kubernetes Service succeeded"
done
vm shell freeze-control -- sudo k3s kubectl get nodes
vm shell freeze-control -- sudo k3s kubectl get pods -A -o wide

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
: "${VM_BIN:?set VM_BIN to the vm under test}"
: "${VM_STATE:?set VM_STATE to the isolated state directory}"
work=${FREEZE_WORK:-$HOME/freeze-test}
bundle="$work/bundle"
vm() { "$VM_BIN" --state-dir "$VM_STATE" "$@"; }
vm shell freeze-control -- sudo k3s kubectl rollout status daemonset/freeze-http --timeout=300s
vm shell freeze-control -- sudo k3s kubectl get nodes -o json > "$work/nodes-before.json"
vm shell freeze-control -- sudo k3s kubectl get configmap freeze-marker -o json > "$work/configmap-before.json"
"$(dirname "$0")/verify-cluster.sh"
vm stack freeze freeze-kube --output "$bundle"
vm ps
vm stack down --force freeze-kube
python3 - "$bundle" "$VM_STATE" <<'PY'
import json,pathlib,sys
bundle=json.loads((pathlib.Path(sys.argv[1])/'bundle.json').read_text())
for chunk in bundle['machines'].values():
    assert not (pathlib.Path(sys.argv[2])/'machines'/chunk['spec']['id']).exists(), 'original machine storage survived teardown'
for chunk in bundle.get('devices', {}).values():
    assert not (pathlib.Path(sys.argv[2])/'devices'/chunk['spec']['id']).exists(), 'original device storage survived teardown'
print('Original machine and device storage removed')
PY
vm stack restore "$bundle"
"$(dirname "$0")/verify-cluster.sh"

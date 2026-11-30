#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
: "${VM_INTEGRATION_VM_BINARY:?VM_INTEGRATION_VM_BINARY is required}"
readonly VM_BINARY="$VM_INTEGRATION_VM_BINARY"
readonly EXAMPLE_DIR=/home/vm/examples/k8s-vm-runtime

outer_vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

kube_host() {
  outer_vm shell kube-host -- "$@"
}

runtime_pod() {
  local pod
  pod=$(kube_host sudo microk8s kubectl get pods -n vm-system \
    -l app=vmctl --field-selector=status.phase=Running \
    --sort-by=.metadata.creationTimestamp -o name | tail -n 1)
  pod=${pod#pod/}
  if [[ -z "$pod" ]]; then
    printf 'k8s-vm-runtime: no running runtime pod was found\n' >&2
    return 1
  fi
  printf '%s\n' "$pod"
}

assert_systemd_free_runtime() {
  local pod=$1
  kube_host sudo microk8s kubectl exec -n vm-system "$pod" -c runtime -- \
    sh -ceu '
      pid_one=$(tr "\000" " " </proc/1/cmdline)
      case "$pid_one" in
        *vm-k8s-supervisor*) ;;
        *)
          printf "runtime PID 1 is not vm-k8s-supervisor: %s\n" "$pid_one" >&2
          exit 1
          ;;
      esac

      for process_name in /proc/[0-9]*/comm; do
        [ -r "$process_name" ] || continue
        if [ "$(cat "$process_name")" = systemd ]; then
          printf "runtime container unexpectedly has a systemd manager\n" >&2
          exit 1
        fi
      done

      for manager_socket in \
        /run/systemd/private \
        /run/user/1000/systemd/private \
        "$XDG_RUNTIME_DIR/systemd/private"; do
        if [ -S "$manager_socket" ]; then
          printf "runtime container unexpectedly exposes systemd manager socket %s\n" \
            "$manager_socket" >&2
          exit 1
        fi
      done
    '
}

verify_example() {
  local pod
  pod=$(runtime_pod)
  assert_systemd_free_runtime "$pod"
  kube_host env KUBE_SUDO=1 "$EXAMPLE_DIR/verify.sh"
}

initial_pod=$(runtime_pod)
verify_example

kube_host sudo microk8s kubectl delete pod "$initial_pod" \
  -n vm-system --wait
kube_host sudo microk8s kubectl rollout status deployment/vmctl \
  -n vm-system --timeout=15m

replacement_pod=$(runtime_pod)
if [[ "$replacement_pod" == "$initial_pod" ]]; then
  printf 'k8s-vm-runtime: runtime pod identity did not change after replacement\n' >&2
  exit 1
fi
restart_count=$(kube_host sudo microk8s kubectl get pod "$replacement_pod" \
  -n vm-system -o jsonpath='{.status.containerStatuses[0].restartCount}')
if [[ "$restart_count" != 0 ]]; then
  printf 'k8s-vm-runtime: replacement pod restarted %s times\n' \
    "$restart_count" >&2
  exit 1
fi

verify_example

printf '%s\n' \
  'k8s-vm-runtime: the systemd-free runtime reconciled its stack after pod replacement.'

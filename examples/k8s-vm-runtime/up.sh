#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

example_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
KUBECTL_BIN=${KUBECTL_BIN:-/snap/microk8s/current/kubectl}
KUBECONFIG=${KUBECONFIG:-/var/snap/microk8s/current/credentials/client.config}
image=${VM_K8S_IMAGE:-vm-runtime:dev}

[[ "$image" =~ ^[A-Za-z0-9._/@:-]+$ ]] || {
  printf 'invalid container image reference: %s\n' "$image" >&2
  exit 1
}

kube() {
  if [[ ${KUBE_SUDO:-} == 1 ]]; then
    sudo "$KUBECTL_BIN" --kubeconfig "$KUBECONFIG" "$@"
  else
    "$KUBECTL_BIN" --kubeconfig "$KUBECONFIG" "$@"
  fi
}

kube apply -f "$example_dir/k8s/networks.yaml"
kube create configmap vmctl-stack -n vm-system \
  --from-file=vm.yaml="$example_dir/vm.yaml" \
  --dry-run=client -o yaml | kube apply -f -
sed "s|image: vm-runtime:dev|image: $image|g" \
  "$example_dir/k8s/workloads.yaml" | kube apply -f -
if [[ -c /dev/kvm ]]; then
  kube patch deployment/vmctl -n vm-system --type=strategic \
    --patch-file "$example_dir/k8s/kvm-patch.yaml"
else
  printf 'KVM is unavailable; the runtime pod will use QEMU software emulation.\n' >&2
fi

kube rollout status deployment/nico-services -n vm-system --timeout=5m
kube rollout status deployment/vmctl -n vm-system --timeout=30m

printf 'Kubernetes runtime and NICo stand-in are ready\n'

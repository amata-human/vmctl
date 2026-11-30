#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

KUBECTL_BIN=${KUBECTL_BIN:-/snap/microk8s/current/kubectl}
KUBECONFIG=${KUBECONFIG:-/var/snap/microk8s/current/credentials/client.config}

kube() {
  if [[ ${KUBE_SUDO:-} == 1 ]]; then
    sudo "$KUBECTL_BIN" --kubeconfig "$KUBECONFIG" "$@"
  else
    "$KUBECTL_BIN" --kubeconfig "$KUBECONFIG" "$@"
  fi
}

kube delete namespace vm-system --ignore-not-found --wait --timeout=10m
for firewall in iptables ip6tables; do
  if sudo "$firewall" -w -C FORWARD \
      -m physdev --physdev-is-bridged \
      -m comment --comment vm-k8s-l2-transit \
      -j ACCEPT 2>/dev/null; then
    sudo "$firewall" -w -D FORWARD \
      -m physdev --physdev-is-bridged \
      -m comment --comment vm-k8s-l2-transit \
      -j ACCEPT
  fi
done
for bridge in nico-vm-admin nico-vm-fabric; do
  if ip link show dev "$bridge" >/dev/null 2>&1; then
    sudo ip link delete dev "$bridge" type bridge
  fi
done

printf 'removed the runtime namespace, PVC, forwarding rules, and node bridges\n'

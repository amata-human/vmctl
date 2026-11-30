#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

sudo "${VM_BIN:-vm}" host setup --apply --skip-deps \
  --user-id "${VM_K8S_UID:-1000}"

for bridge in nico-vm-admin nico-vm-fabric; do
  if ! ip link show dev "$bridge" >/dev/null 2>&1; then
    sudo ip link add name "$bridge" type bridge
  fi
  ip -d link show dev "$bridge" | grep -q ' bridge ' || {
    printf '%s exists but is not a Linux bridge\n' "$bridge" >&2
    exit 1
  }
  if ip -4 -o address show dev "$bridge" scope global | grep -q .; then
    printf '%s must remain unnumbered\n' "$bridge" >&2
    exit 1
  fi
  sudo ip link set dev "$bridge" mtu 1500 up
done

for firewall in iptables ip6tables; do
  sudo "$firewall" -w -C FORWARD \
    -m physdev --physdev-is-bridged \
    -m comment --comment vm-k8s-l2-transit \
    -j ACCEPT 2>/dev/null \
    || sudo "$firewall" -w -I FORWARD 1 \
      -m physdev --physdev-is-bridged \
      -m comment --comment vm-k8s-l2-transit \
      -j ACCEPT
done

printf 'prepared node bridges and transparent bridged-frame forwarding\n'

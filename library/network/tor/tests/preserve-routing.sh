#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
[[ $EUID == 0 && ${VM_TOR_ROUTING_TEST:-} == 1 ]] || {
  echo 'Run this only in the disposable ToR library acceptance VM.' >&2
  exit 1
}
# Exercise kernel state owned by a routing daemon, without a site topology.
# In particular, nexthop objects without an interface were deleted globally
# when networkd reconfigured an unrelated link.
ip nexthop add id 42900 blackhole proto zebra
ip route add 198.51.100.254/32 nhid 42900 proto bgp
systemctl restart systemd-networkd
sleep 2
ip -j nexthop show id 42900 | jq -e 'any(.[]; .id == 42900 and .protocol == "zebra")' >/dev/null
ip -j route show 198.51.100.254/32 |
  jq -e 'any(.[]; (.dst == "198.51.100.254" or .dst == "198.51.100.254/32") and .protocol == "bgp" and .nhid == 42900)' >/dev/null
ip route del 198.51.100.254/32
ip nexthop del id 42900
echo 'Networkd preserved the routing daemon route and nexthop across restart.'

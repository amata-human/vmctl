#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -eu
if [ "$#" -ne 3 ]; then
  echo 'usage: vm-tor-configure-port NAME MAC MTU' >&2
  exit 2
fi
name=$1
mac=$2
mtu=$3
interface=
for entry in "${VM_TOR_SYS_CLASS_NET:-/sys/class/net}"/*; do
  [ "$(cat "$entry/address")" = "$mac" ] || continue
  interface=${entry##*/}
  break
done
[ -n "$interface" ] || {
  printf '%s\n' 'ToR port is missing' "  port: $name" "  expected MAC: $mac" \
    '  hint: attach the configured port to the ToR VM' >&2
  exit 1
}
if [ "$interface" != "$name" ]; then
  ip link set dev "$interface" down
  ip link set dev "$interface" name "$name"
fi
# Carrier and BGP neighbor state are not prerequisites for switch readiness.
ip link set dev "$name" mtu "$mtu" up

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

configure_dhcp() {
  local interface=$1 address=$2 first=$3 last=$4 lease_file=$5
  ip address replace "$address" dev "$interface"
  ip link set dev "$interface" up
  dnsmasq \
    --no-daemon \
    --port=0 \
    --interface="$interface" \
    --bind-interfaces \
    --dhcp-authoritative \
    --dhcp-range="$first,$last,255.255.255.0,1h" \
    --dhcp-option=3 \
    --dhcp-option=6 \
    --dhcp-leasefile="$lease_file" \
    --pid-file="${lease_file%.leases}.pid" \
    --log-dhcp \
    --log-facility=- &
}

configure_dhcp \
  admin-nico 10.91.0.3/24 10.91.0.100 10.91.0.199 /run/admin.leases
admin_pid=$!
configure_dhcp \
  fabric-nico 10.92.0.3/24 10.92.0.100 10.92.0.199 /run/fabric.leases
fabric_pid=$!

stop_services() {
  local status=$?
  trap - EXIT INT TERM
  kill "$admin_pid" "$fabric_pid" 2>/dev/null || true
  wait "$admin_pid" 2>/dev/null || true
  wait "$fabric_pid" 2>/dev/null || true
  exit "$status"
}
trap stop_services EXIT INT TERM

install -m 0600 /dev/null /run/nico-services-ready
wait -n "$admin_pid" "$fabric_pid"

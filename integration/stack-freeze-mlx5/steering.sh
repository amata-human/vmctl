#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
: "${VM_BIN:?set VM_BIN}"
: "${VM_STATE:?set VM_STATE}"
mode=${1:?prepare or verify}
vm() { "$VM_BIN" --state-dir "$VM_STATE" "$@"; }
index=10
for node in freeze-control freeze-worker-a freeze-worker-b; do
  if [[ $mode == prepare ]]; then
    vm cp "$(dirname "$0")/steering.py" "$node:/tmp/freeze-steering.py"
    vm shell "$node" -- sudo bash -s -- "192.168.77.$index" <<'GUEST'
set -euo pipefail
interface=$(cat /var/lib/vmctl-freeze-net/interface)
[[ $(basename "$(readlink -f "/sys/class/net/$interface/device/driver")") == mlx5_core ]]
ethtool -K "$interface" ntuple on
ethtool -U "$interface" flow-type udp4 dst-port 39999 action -1 loc 1001
ethtool -U "$interface" flow-type udp4 dst-port 39998 action 0 loc 1002
ethtool -n "$interface" > /var/lib/vmctl-freeze-net/rules.before
install -m 0755 /tmp/freeze-steering.py /usr/local/lib/freeze-steering.py
systemd-run --unit=freeze-steering-echo --property=Restart=on-failure python3 /usr/local/lib/freeze-steering.py server "$1"
GUEST
  elif [[ $mode != verify ]]; then
    echo 'expected prepare or verify' >&2
    exit 1
  fi
  vm shell "$node" -- sudo bash -s <<'GUEST'
set -euo pipefail
interface=$(cat /var/lib/vmctl-freeze-net/interface)
[[ $(basename "$(readlink -f "/sys/class/net/$interface/device/driver")") == mlx5_core ]]
ethtool -n "$interface" > /var/lib/vmctl-freeze-net/rules.after
cmp /var/lib/vmctl-freeze-net/rules.before /var/lib/vmctl-freeze-net/rules.after
systemctl is-active freeze-steering-echo.service
printf '%s: mlx5 driver and installed steering rules preserved\n' "$interface"
GUEST
  index=$((index+1))
done
vm shell freeze-control -- python3 /usr/local/lib/freeze-steering.py check 192.168.77.11
vm shell freeze-worker-a -- python3 /usr/local/lib/freeze-steering.py check 192.168.77.12
vm shell freeze-worker-b -- python3 /usr/local/lib/freeze-steering.py check 192.168.77.10

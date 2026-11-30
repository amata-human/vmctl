#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail

devices=()
for path in /sys/bus/pci/devices/*; do
  if [[ $(cat "$path/vendor") == 0x1234 ]]; then
    case $(cat "$path/device") in 0x11f0|0x11f1|0x11f2|0x11f3) ;; *) continue ;; esac
    devices+=("$path")
  fi
done
# Sysfs glob order is PCI address order, matching the stack's binding-name order.
index=${2:-0}
expected=${3:-1}
[[ ${#devices[@]} == "$expected" ]] || { echo "Expected $expected simple PCI devices; found ${#devices[@]}." >&2; exit 1; }
[[ $index =~ ^[0-9]+$ && $index -lt ${#devices[@]} ]] || { echo 'Invalid device index.' >&2; exit 1; }
device=${devices[$index]}
bar=0
case $(cat "$device/device") in
  0x11f2) bar=1 ;;
  0x11f3) bar=5 ;;
esac

if [[ $1 == polling ]]; then
  printf '1\n' >"$device/enable"
  exec /tmp/doorbell-check "$device" unused polling /tmp/doorbell-ready-0 "$bar"
fi

if [[ $1 == prepare ]]; then
  # Scheduled upgrades can hold a shutdown inhibitor and reject the power key
  # used by vm stop. Keep lifecycle checks deterministic in these disposable VMs.
  systemctl disable --now apt-daily.timer apt-daily-upgrade.timer
  for service in apt-daily.service apt-daily-upgrade.service; do
    deadline=$((SECONDS + 600))
    while :; do
      state=$(systemctl show "$service" -p ActiveState --value)
      case $state in
        inactive|failed) break ;;
        active|activating|deactivating) ;;
        *) echo "Unexpected state for $service: $state" >&2; exit 1 ;;
      esac
      (( SECONDS < deadline )) || { echo "Timed out waiting for $service to finish." >&2; exit 1; }
      sleep 1
    done
  done
  # UIO is only an interrupt observer for this test, not a device runtime.
  if ! modinfo uio_pci_generic >/dev/null 2>&1; then
    apt-get update
    DEBIAN_FRONTEND=noninteractive apt-get install -y "linux-modules-extra-$(uname -r)"
  fi
  modprobe uio_pci_generic
  if [[ ! -L $device/driver ]]; then
    printf '%s\n' uio_pci_generic >"$device/driver_override"
    printf '%s\n' "${device##*/}" >/sys/bus/pci/drivers_probe
  fi
  [[ $(basename "$(readlink "$device/driver")") == uio_pci_generic ]]
  echo "Native PCI endpoint: $device"
  if [[ $(cat "$device/device") != 0x11f0 ]]; then
    /tmp/doorbell-check "$device" unused layout unused "$bar"
  fi
  exit 0
fi

shopt -s nullglob
uio=("$device"/uio/uio*)
[[ ${#uio[@]} == 1 ]] || { echo 'Expected one UIO interrupt observer.' >&2; exit 1; }
exec /tmp/doorbell-check "$device" "/dev/${uio[0]##*/}" "$1" "/tmp/doorbell-ready-$index" "$bar" "${4:-single}"

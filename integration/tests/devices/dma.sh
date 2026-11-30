#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
# Run while the membership stack is live; the owning acceptance workflow cleans
# up its VMs on success and failure. No root-host module or driver is installed.
set -euo pipefail
# shellcheck source=common.sh
. "$(dirname -- "${BASH_SOURCE[0]}")/common.sh"

for machine in membership-host membership-dpu; do
  count=1
  [[ $machine != membership-dpu ]] || count=2
  vm_for "$LOCAL_STATE" cp "$TEST_DIR/dma-check.c" "$machine:/tmp/dma-check.c"
  vm_for "$LOCAL_STATE" shell "$machine" -- sudo bash -s -- "$count" <<'GUEST'
set -euo pipefail
expected=$1
work=$(mktemp -d /tmp/vmctl-dma.XXXXXX)
cleanup() {
  status=$?
  trap - EXIT
  if [[ -d /sys/module/vmctl_dma_check ]]; then rmmod vmctl_dma_check || status=1; fi
  rm -rf -- "$work" || status=1
  exit "$status"
}
trap cleanup EXIT
systemctl disable --now apt-daily.timer apt-daily-upgrade.timer
export DEBIAN_FRONTEND=noninteractive
apt-get -o DPkg::Lock::Timeout=180 update
apt-get -o DPkg::Lock::Timeout=180 install -y --no-install-recommends build-essential "linux-headers-$(uname -r)"
cp /tmp/dma-check.c "$work/vmctl_dma_check.c"
printf 'obj-m += vmctl_dma_check.o\n' > "$work/Makefile"
make -s -C "/lib/modules/$(uname -r)/build" M="$work" modules
for path in /sys/bus/pci/devices/*; do
  [[ $(cat "$path/vendor") == 0x1234 ]] || continue
  case $(cat "$path/device") in 0x11f1|0x11f2|0x11f3) ;; *) continue ;; esac
  if [[ -L $path/driver ]]; then printf '%s' "${path##*/}" > "$path/driver/unbind"; fi
done
insmod "$work/vmctl_dma_check.ko"
[[ $(cat /sys/module/vmctl_dma_check/parameters/passed) == "$expected" ]]
echo "VMCTL_DMA_GUEST_PASSED attachments=$expected"
GUEST
done

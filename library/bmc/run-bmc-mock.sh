#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu

. /etc/vm/bmc-defaults
. /etc/vm/environment

: "${BMC_MOCK_IMAGE:?BMC_MOCK_IMAGE is required}"
: "${BMC_HARDWARE_PROFILE:?BMC_HARDWARE_PROFILE is required}"
: "${BMC_MACHINE_ROLE:?BMC_MACHINE_ROLE is required}"
: "${BMC_INSTANCE_INDEX:?BMC_INSTANCE_INDEX is required}"
: "${BMC_DPU_BMC_FIRMWARE:?BMC_DPU_BMC_FIRMWARE is required}"
: "${BMC_DPU_UEFI_FIRMWARE:?BMC_DPU_UEFI_FIRMWARE is required}"
: "${BMC_DPU_BSP_FIRMWARE:?BMC_DPU_BSP_FIRMWARE is required}"
: "${BMC_DPU_CEC_FIRMWARE:?BMC_DPU_CEC_FIRMWARE is required}"
: "${BMC_DPU_NIC_FIRMWARE:?BMC_DPU_NIC_FIRMWARE is required}"

BMC_DPU_COUNT=${BMC_DPU_COUNT:-1}
BMC_DPU_INDEX=${BMC_DPU_INDEX:-0}
BMC_PORT=${BMC_PORT:-443}

case "$BMC_MOCK_IMAGE" in *[!A-Za-z0-9._:/@-]*|'') echo "invalid BMC_MOCK_IMAGE" >&2; exit 2 ;; esac
case "$BMC_HARDWARE_PROFILE" in *[!A-Za-z0-9_-]*|'') echo "invalid BMC_HARDWARE_PROFILE" >&2; exit 2 ;; esac
case "$BMC_MACHINE_ROLE" in host|dpu) ;; *) echo "invalid BMC_MACHINE_ROLE" >&2; exit 2 ;; esac
for numeric in "$BMC_INSTANCE_INDEX" "$BMC_DPU_COUNT" "$BMC_DPU_INDEX" "$BMC_PORT"; do
  case "$numeric" in *[!0-9]*|'') echo "invalid numeric BMC configuration" >&2; exit 2 ;; esac
done
for firmware in \
  "$BMC_DPU_BMC_FIRMWARE" \
  "$BMC_DPU_UEFI_FIRMWARE" \
  "$BMC_DPU_BSP_FIRMWARE" \
  "$BMC_DPU_CEC_FIRMWARE" \
  "$BMC_DPU_NIC_FIRMWARE"; do
  case "$firmware" in
    *[!A-Za-z0-9_./,:=@-]*|'') echo "invalid DPU firmware configuration" >&2; exit 2 ;;
  esac
done
if ! podman image exists "$BMC_MOCK_IMAGE"; then
  echo "BMC container is missing from this image; rebuild with the required container: $BMC_MOCK_IMAGE" >&2
  exit 1
fi
# Account state belongs to this guest, not the disposable container layer.
# The virsh shim's media drive record lives in the named Podman volume
# vm-bmc-virsh-media, because inserted media outlive the container.
install -d -m 0700 /var/lib/vm-bmc-mock
set -- \
  --state-file /var/lib/vm-bmc-mock/accounts.json \
  --port "$BMC_PORT" \
  --machine-role "$BMC_MACHINE_ROLE" \
  --state-backend libvirt \
  --hardware-profile "$BMC_HARDWARE_PROFILE" \
  --dpu-count "$BMC_DPU_COUNT" \
  --instance-index "$BMC_INSTANCE_INDEX" \
  --libvirt-domain power-target \
  --libvirt-uri vm:///system \
  --virsh-path /usr/local/libexec/vm-bmc-virsh
if [ "$BMC_DPU_COUNT" -gt 0 ]; then
  set -- "$@" \
    --dpu-bmc-firmware "$BMC_DPU_BMC_FIRMWARE" \
    --dpu-uefi-firmware "$BMC_DPU_UEFI_FIRMWARE" \
    --dpu-bsp-firmware "$BMC_DPU_BSP_FIRMWARE" \
    --dpu-cec-firmware "$BMC_DPU_CEC_FIRMWARE" \
    --dpu-nic-firmware "$BMC_DPU_NIC_FIRMWARE"
fi
if [ "$BMC_MACHINE_ROLE" = dpu ]; then
  set -- "$@" --dpu-index "$BMC_DPU_INDEX"
fi

# Optional: the virsh shim escalates its own GracefulRestart to ForceRestart
# after this delay (library/bmc/shims/README.md). Unset leaves it off.
set -- "$BMC_MOCK_IMAGE" "$@"
if [ -n "${VM_BMC_GRACEFUL_RESTART_FORCE_AFTER:-}" ]; then
  case "$VM_BMC_GRACEFUL_RESTART_FORCE_AFTER" in
    *[!0-9a-z.]*) echo "invalid VM_BMC_GRACEFUL_RESTART_FORCE_AFTER" >&2; exit 2 ;;
  esac
  set -- --env "VM_BMC_GRACEFUL_RESTART_FORCE_AFTER=$VM_BMC_GRACEFUL_RESTART_FORCE_AFTER" "$@"
fi

exec podman run --pull=never \
  --rm \
  --replace \
  --name vm-bmc-mock \
  --network host \
  --security-opt seccomp=unconfined \
  --volume /var/lib/vm-bmc-mock:/var/lib/vm-bmc-mock:rw \
  --volume vm-bmc-virsh-media:/var/lib/vm-bmc-virsh:rw \
  --volume /usr/local/libexec/vm-bmc-virsh:/usr/local/libexec/vm-bmc-virsh:ro \
  "$@"

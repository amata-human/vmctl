#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
fixture_dir=$TEST_DIR
if [[ "$(uname -m)" == aarch64 ]]; then
  fixture_dir="$VM_INTEGRATION_STATE_DIR/command-pxe-arm64"
fi
readonly VM_BINARY="${VM_INTEGRATION_VM_BINARY:-/usr/local/bin/vm}"
readonly SYSTEM_URL='https://10.78.0.3/redfish/v1/Systems/1'
readonly RESET_URL="$SYSTEM_URL/Actions/ComputerSystem.Reset"
readonly INSTALLED_MARKER='command-pxe-network-installed'

vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

vm_with_timeout() {
  local timeout_seconds=$1
  shift
  timeout --foreground "${timeout_seconds}s" \
    "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

expect_redfish_status() {
  local stage=$1 method=$2 url=$3 payload=$4 expected=$5 response_status status
  local -a arguments=(
    --silent --show-error --insecure
    --connect-timeout 5 --max-time 30
    --output /dev/null --write-out '%{http_code}'
    --user root:redfish
    --request "$method"
  )
  if [[ -n "$payload" ]]; then
    arguments+=(--header 'Content-Type: application/json' --data "$payload")
  fi
  if response_status=$(vm_with_timeout 45 shell tower -- curl "${arguments[@]}" "$url"); then
    :
  else
    status=$?
    return "$status"
  fi
  if [[ "$response_status" != "$expected" ]]; then
    printf '%s returned HTTP %s; expected %s\n' \
      "$stage" "$response_status" "$expected" >&2
    return 1
  fi
  printf 'command-pxe: %s returned HTTP %s\n' "$stage" "$response_status"
}

wait_for_installed_boot() {
  local previous_boot=$1 timeout_seconds=$2 label=$3
  local current_boot deadline
  deadline=$((SECONDS + timeout_seconds))
  while (( SECONDS < deadline )); do
    if current_boot=$(vm_with_timeout 45 shell target -- sh -ceu \
        'test "$(cat /etc/command-pxe-image)" = "command-pxe-network-installed"; cat /proc/sys/kernel/random/boot_id' \
        2>/dev/null) \
        && [[ -n "$current_boot" && "$current_boot" != "$previous_boot" ]]; then
      printf '%s\n' "$current_boot"
      return
    fi
    sleep 5
  done
  printf 'target did not reach %s within %s seconds\n' "$label" "$timeout_seconds" >&2
  return 1
}

installer_request_count() {
  local arch=amd64
  if [[ "$(uname -m)" == aarch64 ]]; then arch=arm64; fi
  vm_with_timeout 45 shell tower -- sudo awk -v iso="/ubuntu-26.04-live-server-$arch.iso" \
    '$7 == iso { count++ } END { print count + 0 }' \
    /var/log/nginx/access.log
}

vm_with_timeout 45 stack ps -f "$fixture_dir/vm.yaml"
if vm_with_timeout 45 shell target -- test -e /etc/command-pxe-image; then
  printf 'target already contains the network-installed marker before Redfish PXE is armed\n' >&2
  exit 1
fi
initial_boot=$(vm_with_timeout 45 shell target -- cat /proc/sys/kernel/random/boot_id)
[[ -n "$initial_boot" ]] || { printf 'target returned an empty initial disk boot ID\n' >&2; exit 1; }
printf 'command-pxe: target initially booted from its existing disk\n'

if [[ "${VM_INTEGRATION_PXE_POWER_POLLING:-0}" == 1 ]]; then
  # shellcheck source=validate-power-polling.sh
  ( source "$TEST_DIR/validate-power-polling.sh" )
else
  expect_redfish_status 'PXE one-shot override' PATCH "$SYSTEM_URL" \
    '{"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Pxe"}}' 204
  expect_redfish_status 'installer restart' POST "$RESET_URL" \
    '{"ResetType":"ForceRestart"}' 204
fi
installed_boot=$(wait_for_installed_boot "$initial_boot" 3600 'the PXE-installed image')
requests_after_install=$(installer_request_count)
if (( requests_after_install < 1 )); then
  printf 'tower recorded no PXE installer ISO request\n' >&2
  exit 1
fi
printf 'command-pxe: target booted and installed the tower-served network image\n'

expect_redfish_status 'disk-only restart' POST "$RESET_URL" \
  '{"ResetType":"ForceRestart"}' 204
disk_boot=$(wait_for_installed_boot "$installed_boot" 300 'the subsequent disk boot')
[[ -n "$disk_boot" ]] || { printf 'target returned an empty subsequent disk boot ID\n' >&2; exit 1; }
requests_after_disk_restart=$(installer_request_count)
if [[ "$requests_after_disk_restart" != "$requests_after_install" ]]; then
  printf 'PXE installer was requested again after the one-shot override was consumed\n' >&2
  printf '  requests after install: %s\n' "$requests_after_install" >&2
  printf '  requests after disk restart: %s\n' "$requests_after_disk_restart" >&2
  exit 1
fi

printf 'command-pxe armed PXE through Redfish, installed the network image, and consumed the VMD boot-once flag before the next restart.\n'

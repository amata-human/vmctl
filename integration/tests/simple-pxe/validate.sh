#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly VM_BINARY="${VM_INTEGRATION_VM_BINARY:-/usr/local/bin/vm}"

"$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" \
  stack ps -f "$TEST_DIR/vm.yaml"
if ! "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" shell workload -- \
    sh -ceu '
    . /etc/os-release
    test "$VERSION_ID" = 26.04
    if ! getent ahostsv4 archive.ubuntu.com >/dev/null; then
      printf "DHCP DNS validation failed.\n" >&2
      cat /etc/resolv.conf >&2
      ip -4 address show >&2
      ip -4 route show >&2
      if command -v resolvectl >/dev/null 2>&1; then
        resolvectl status >&2 || true
      fi
      exit 2
    fi
    printf "workload version=%s, vsock shell, and DHCP DNS validated.\n" "$VERSION_ID"
  '; then
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" shell dhcp-server -- \
    sh -c '
      printf "DHCP server diagnostics:\n" >&2
      cat /etc/dnsmasq.d/vm.conf >&2
      ip -4 address show >&2
      ip -4 route show >&2
      getent ahostsv4 archive.ubuntu.com >&2 || true
      journalctl --no-pager -u dnsmasq.service -n 30 >&2 || true
    ' || true
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" shell nat-gateway -- \
    sh -c '
      printf "NAT gateway diagnostics:\n" >&2
      ip -4 address show >&2
      ip -4 route show >&2
      if command -v resolvectl >/dev/null 2>&1; then
        resolvectl status >&2 || true
      fi
    ' || true
  exit 2
fi
"$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" shell dhcp-server -- \
  sh -ceu "sudo grep -Fiq '02:00:00:77:00:10' /var/lib/misc/dnsmasq.leases; printf 'DHCP lease validated.\\n'"
"$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" shell pxe-server -- \
  sh -ceu "sudo grep -Fq 'GET /ubuntu-26.04-live-server-amd64.iso' /var/log/nginx/access.log; printf 'PXE installer request validated.\\n'"

printf 'simple-pxe installed and booted its workload from disk.\n'

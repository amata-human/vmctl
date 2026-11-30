#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
# shellcheck source=common.sh
. "$(dirname -- "${BASH_SOURCE[0]}")/common.sh"

cleanup() {
  local status=$?
  trap - EXIT
  vm_for "$LOCAL_STATE" stack down --force -f "$VPD_STACK" || status=1
  exit "$status"
}
trap cleanup EXIT

vm_for "$LOCAL_STATE" stack up -f "$VPD_STACK"
for run in 1 2; do
  vm_for "$LOCAL_STATE" cp "$TEST_DIR/vpd-guest.py" vpd-reader:/tmp/vpd-guest.py
  vm_for "$LOCAL_STATE" shell vpd-reader -- sudo python3 /tmp/vpd-guest.py
  if [[ $run == 1 ]]; then
    vm_for "$LOCAL_STATE" stack stop -f "$VPD_STACK"
    vm_for "$LOCAL_STATE" stack up -f "$VPD_STACK"
  fi
done
echo 'PCI_VPD_ACCEPTANCE_PASSED'

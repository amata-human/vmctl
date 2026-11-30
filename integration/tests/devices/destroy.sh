#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
# shellcheck source=common.sh
. "$(dirname -- "${BASH_SOURCE[0]}")/common.sh"

status=0
vm_for "$LOCAL_STATE" stack down --force -f "$VPD_STACK" || status=$?
vm_for "$LOCAL_STATE" stack down --force --remove-orphans -f "$MEMBERSHIP_STACK" || status=$?
vm_for "$LOCAL_STATE" stack down --force --remove-orphans -f "$MULTIPLE_STACK" || status=$?
vm_for "$LOCAL_STATE" stack down --force --remove-orphans -f "$LOCAL_STACK" || status=$?
vm_for "$LEFT_STATE" stack down --force --remove-orphans -f "$LEFT_STACK" || status=$?
vm_for "$RIGHT_STATE" stack down --force --remove-orphans -f "$RIGHT_STACK" || status=$?
exit "$status"

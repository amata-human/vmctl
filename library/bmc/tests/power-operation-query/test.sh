#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

# shellcheck source=/dev/null
. "${VM_LIBRARY_TEST_HELPERS:?VM_LIBRARY_TEST_HELPERS is required}"

library_test_task 'enable BMC power operation query assertions' \
  export VM_LIBRARY_TEST_POWER_OPERATION_QUERY=1

# The shared test owns its task sections; do not nest them inside another task.
# shellcheck source=../redfish-power/test.sh
. "$(dirname -- "${BASH_SOURCE[0]}")/../redfish-power/test.sh"

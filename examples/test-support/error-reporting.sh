#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

report_example_test_failure() {
  local status=$1
  local script=$2
  local line=$3
  local command=$4

  trap - ERR
  printf 'Example test command failed\n' >&2
  printf '  script: %s\n' "$script" >&2
  printf '  line: %s\n' "$line" >&2
  printf '  command: %s\n' "$command" >&2
  printf '  hint: correct the command or its inputs, then rerun this focused test\n' >&2
  exit "$status"
}

enable_example_test_error_reporting() {
  set -E
  trap 'report_example_test_failure "$?" "${BASH_SOURCE[0]}" "$LINENO" "$BASH_COMMAND"' ERR
}

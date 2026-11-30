#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

test_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
support_dir=$(cd -- "$test_dir/../.." && pwd)
. "$support_dir/error-reporting.sh"
enable_example_test_error_reporting

fixture=$test_dir/testdata/failure.sh
status=0
output=$(bash "$fixture" 2>&1) || status=$?

[[ "$status" -eq 1 ]]
grep -Fq 'Example test command failed' <<<"$output"
grep -Fq "  script: $fixture" <<<"$output"
grep -Eq '^  line: [0-9]+$' <<<"$output"
grep -Fq '  command: false' <<<"$output"
grep -Fq '  hint: correct the command or its inputs, then rerun this focused test' \
  <<<"$output"

printf 'Example test failures report the script, line, and command.\n'

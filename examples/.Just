# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

# List every discoverable example test key.
[group("test")]
[working-directory: "."]
test-examples-list:
    @bash examples/run-test.sh --list

# Validate all example test definitions, or one named test, without running them.
[group("check")]
[working-directory: "."]
check-examples name="all":
    bash examples/run-test.sh --check "{{ name }}"

# Run all example tests, or one named test.
[group("test")]
[working-directory: "."]
test-examples name="all":
    bash examples/run-test.sh --test "{{ name }}"

# Prune unused image versions from the selected example VM state catalog.
[group("cleanup")]
[working-directory: "."]
prune-examples: build
    #!/usr/bin/env bash
    set -euo pipefail

    repository_directory="{{ source_directory() }}/.."
    "$repository_directory/build/bin/vm" image prune

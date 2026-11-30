# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

# Prune unused image versions from every reusable-library VM state catalog.
[group("cleanup")]
[working-directory: "."]
prune-library: build
    #!/usr/bin/env bash
    set -euo pipefail

    repository_directory="{{ source_directory() }}/.."
    state_root="${VM_LIBRARY_TEST_STATE_DIR:-$repository_directory/.state}"
    bash "$repository_directory/scripts/prune-state-images.sh" \
        "$repository_directory/build/bin/vm" "$state_root"

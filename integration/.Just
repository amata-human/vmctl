# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

# Prune unused image versions from every integration VM state catalog.
[group("cleanup")]
[working-directory: "."]
prune-integration: build
    #!/usr/bin/env bash
    set -euo pipefail

    repository_directory="{{ source_directory() }}/.."
    state_roots=(
        "$repository_directory/integration/.state"
        "$repository_directory/integration/.work"
    )
    shopt -s nullglob
    state_roots+=("$repository_directory"/.state/integration-library-*)
    bash "$repository_directory/scripts/prune-state-images.sh" \
        "$repository_directory/build/bin/vm" "${state_roots[@]}"

# Force-destroy every integration VM and hard-reset all generated integration state.
[group("cleanup")]
[working-directory: "."]
clean-integration: build
    #!/usr/bin/env bash
    set -euo pipefail

    repository_directory="{{ source_directory() }}/.."
    bash "$repository_directory/scripts/clean-integration.sh" \
        "$repository_directory/build/bin/vm" "$repository_directory"

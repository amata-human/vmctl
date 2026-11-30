#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail

# Read-only diagnostics: bound each probe and preserve the original CI outcome
# if a tool is unavailable or a directory cannot be measured.
probe() {
  local status=0
  timeout 30s "$@" || status=$?
  if (( status != 0 )); then
    printf 'Storage probe incomplete (exit %s): %s\n' "$status" "$1" >&2
  fi
}
printf '::group::L1 host storage: %s\n' "${1:-snapshot}"
probe df -hT
probe df -i "$GITHUB_WORKSPACE" "$RUNNER_TEMP"
# Separate invocations intentionally include nested paths; do not sum these
# totals. du reports allocated blocks, including for sparse VM disks.
for directory in /usr /opt /var /home /mnt \
  /opt/hostedtoolcache /usr/local/lib/android /usr/share/dotnet \
  /var/lib/docker /var/lib/containerd /var/cache/apt \
  "$HOME/.cache" "$HOME/go" "$GITHUB_WORKSPACE" "$RUNNER_TEMP" \
  "$GITHUB_WORKSPACE/integration/.work" "$GITHUB_WORKSPACE/integration/.state"; do
  if [[ -d "$directory" ]]; then
    probe sudo -n du -x -B1 --max-depth=1 -- "$directory"
  fi
done
probe docker system df
printf '::endgroup::\n'

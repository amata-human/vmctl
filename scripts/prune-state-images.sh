#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

if (( $# < 2 )); then
  printf 'Usage: %s VM-BINARY STATE-ROOT [STATE-ROOT ...]\n' "$0" >&2
  exit 2
fi

readonly VM_BINARY=$1
shift

if [[ ! -x "$VM_BINARY" ]]; then
  printf 'VM state pruning could not start\n' >&2
  printf '  expected executable: %s\n' "$VM_BINARY" >&2
  printf "  hint: run 'just build', then retry pruning\n" >&2
  exit 1
fi

inventory=$(mktemp)
readonly INVENTORY=$inventory

cleanup() {
  local status=$?
  trap - EXIT
  if ! rm -f -- "$INVENTORY"; then
    printf 'VM state prune inventory could not be removed\n' >&2
    printf '  temporary path: %s\n' "$INVENTORY" >&2
    if (( status == 0 )); then
      status=1
    fi
  fi
  exit "$status"
}
trap cleanup EXIT

for state_root in "$@"; do
  if [[ ! -e "$state_root" && ! -L "$state_root" ]]; then
    continue
  fi
  if [[ ! -d "$state_root" ]]; then
    printf 'VM state root is invalid\n' >&2
    printf '  expected directory: %s\n' "$state_root" >&2
    printf '  hint: remove the invalid state-root override, then retry pruning\n' >&2
    exit 1
  fi
  find "$state_root" -type f -name state.db -printf '%h\0' >>"$INVENTORY"
done

LC_ALL=C sort -z -u -o "$INVENTORY" "$INVENTORY"

found=0
while IFS= read -r -d '' state_directory; do
  found=1
  printf 'Pruning image versions in %s\n' "$state_directory"
  "$VM_BINARY" --state-dir "$state_directory" image prune
done <"$INVENTORY"

if (( found == 0 )); then
  printf 'No VM state catalogs were found.\n'
fi

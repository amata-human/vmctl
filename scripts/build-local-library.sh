#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

if [[ $# -ne 3 ]]; then
  printf 'Usage: %s <vm-binary> <state-directory> <catalog-image>\n' "$0" >&2
  exit 2
fi

readonly VM_BINARY=$1
readonly REQUESTED_STATE_DIRECTORY=$2
readonly IMAGE=$3
readonly REPOSITORY_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
readonly CATALOG_TOOL="$REPOSITORY_DIR/build/bin/vm-library"

[[ -x "$VM_BINARY" ]] || {
  printf 'Repository-built vm is missing: %s\n' "$VM_BINARY" >&2
  exit 1
}
[[ -x "$CATALOG_TOOL" ]] || {
  printf 'Repository-built library catalog tool is missing: %s\n' "$CATALOG_TOOL" >&2
  printf '  hint: run just build before building library images\n' >&2
  exit 1
}
"$REPOSITORY_DIR/scripts/require-library-kvm.sh"

case "$REQUESTED_STATE_DIRECTORY" in
  /*) state_directory=$REQUESTED_STATE_DIRECTORY ;;
  *) state_directory="$REPOSITORY_DIR/$REQUESTED_STATE_DIRECTORY" ;;
esac
readonly STATE_DIRECTORY=$state_directory
install -d -m 0700 "$STATE_DIRECTORY"

source_directory=$("$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" image "$IMAGE" source)
parent=$("$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" image "$IMAGE" parent)
readonly source_directory parent
readonly local_image="library/$IMAGE:latest"

if [[ -n "$parent" ]] \
    && ! "$VM_BINARY" --state-dir "$STATE_DIRECTORY" image layers "library/$parent:latest" >/dev/null 2>&1; then
  printf 'Reusable-library parent image is unavailable\n' >&2
  printf '  requested image: %s\n' "$IMAGE" >&2
  printf '  parent image: library/%s:latest\n' "$parent" >&2
  printf '  state directory: %s\n' "$STATE_DIRECTORY" >&2
  printf '  hint: build or pull the parent image first\n' >&2
  exit 1
fi

build_inputs="$(dirname -- "$source_directory")/build-inputs.sh"
if [[ -f "$build_inputs" ]]; then
  "$build_inputs"
fi
"$VM_BINARY" --state-dir "$STATE_DIRECTORY" image build \
  -t "$local_image" "$source_directory"

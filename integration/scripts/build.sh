#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

action=${1:-}
case "$action" in
  build|push|build-push) ;;
  *)
    printf 'Usage: %s build|push|build-push\n' "$0" >&2
    exit 2
    ;;
esac

if [[ "${VM_INTEGRATION_CONTAINER:-}" != 1 ]]; then
  require_command docker
  run_in_launcher "$REPOSITORY_DIR/integration/scripts/build.sh" "$action"
fi

readonly VM_BINARY="${VM_INTEGRATION_VM_BINARY:-$REPOSITORY_DIR/build/bin/vm}"
require_file "$VM_BINARY"
validate_base_selection
readonly BUILD_ROOT="${VM_INTEGRATION_BUILD_ROOT:-$INTEGRATION_DIR/.work/build}"
readonly STATE_DIR="$BUILD_ROOT/state"
install -d -m 0700 "$BUILD_ROOT" "$STATE_DIR"

verify_layer_count() {
  local target=$1 expected=$2 output
  local -a layers=()
  output=$("$VM_BINARY" --state-dir "$STATE_DIR" image layers "$target")
  mapfile -t layers <<<"$output"
  if [[ ${#layers[@]} -ne $expected ]]; then
    printf 'Image %s has %d layers; expected %d.\n' \
      "$target" "${#layers[@]}" "$expected" >&2
    return 1
  fi
  printf 'Verified %s has %d layers.\n' "$target" "$expected"
}

start_vm_daemon "$VM_BINARY" "$BUILD_ROOT/vm-daemon.log"
trap stop_vm_daemon EXIT

mapfile -t bases < <(integration_bases)
for base in "${bases[@]}"; do
  root_tag=$(local_root_tag "$base")
  local_tag=$(local_l1_tag "$base")
  if [[ "$action" == build || "$action" == build-push ]]; then
    printf 'Building %s from %s\n' "$root_tag" "$INTEGRATION_DIR/roots/$base"
    "$VM_BINARY" --state-dir "$STATE_DIR" build \
      -t "$root_tag" "$INTEGRATION_DIR/roots/$base"
    printf 'Building %s from %s with parent %s\n' \
      "$local_tag" "$INTEGRATION_DIR/bases/$base" "$root_tag"
    "$VM_BINARY" --state-dir "$STATE_DIR" build \
      -t "$local_tag" --from "$root_tag" "$INTEGRATION_DIR/bases/$base"
  fi
  verify_layer_count "$local_tag" 2
  if [[ "$action" == push || "$action" == build-push ]]; then
    push_options=()
    if [[ "${VM_INTEGRATION_PUSH_REPLACE:-}" == 1 ]]; then
      push_options+=(--replace)
    fi
    remote_reference=$(remote_l1_reference "$base")
    printf 'Pushing %s to %s\n' "$local_tag" "$remote_reference"
    "$VM_BINARY" --state-dir "$STATE_DIR" image push \
      "${push_options[@]}" "$local_tag" "$remote_reference"
  fi
done

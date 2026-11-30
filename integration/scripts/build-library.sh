#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

if [[ $# -lt 1 || $# -gt 2 ]]; then
  printf 'Usage: %s <catalog-image> [build|push|build-push]\n' "$0" >&2
  exit 2
fi
readonly TARGET=$1
readonly ACTION=${2:-build-push}
readonly CATALOG_TOOL="$REPOSITORY_DIR/build/bin/vm-library"

case "$ACTION" in
  build | push | build-push) ;;
  *)
    printf 'Unsupported reusable-library action: %s\n' "$ACTION" >&2
    exit 2
    ;;
esac

if [[ "$ACTION" == build || "$ACTION" == build-push ]]; then
  "$REPOSITORY_DIR/scripts/require-library-kvm.sh"
fi

require_file "$CATALOG_TOOL"
"$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" validate >/dev/null
readonly SOURCE_DIR="$("$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" image "$TARGET" source)"
readonly TARGET_SLUG="$("$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" image "$TARGET" slug)"
readonly PARENT="$("$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" image "$TARGET" parent)"
readonly EXPECTED_LAYERS="$("$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" image "$TARGET" layers)"

prepare_host_build_inputs() {
  local build_inputs_script
  build_inputs_script="$(dirname -- "$SOURCE_DIR")/build-inputs.sh"
  if [[ "$ACTION" != build && "$ACTION" != build-push ]]; then
    return
  fi
  if [[ ! -f "$build_inputs_script" ]]; then
    return
  fi
  "$build_inputs_script"
}

if [[ "${VM_INTEGRATION_CONTAINER:-}" != 1 ]]; then
  require_command docker
  prepare_host_build_inputs
  run_in_launcher "$REPOSITORY_DIR/integration/scripts/build-library.sh" "$TARGET" "$ACTION"
fi

require_file "$REPOSITORY_DIR/build/bin/vm"
: "${NVCR_REPOSITORY:?NVCR_REPOSITORY must name the NVCR repository}"
: "${VM_INTEGRATION_LIBRARY_TAG:?VM_INTEGRATION_LIBRARY_TAG must name a library image tag}"

readonly VM_BINARY="$REPOSITORY_DIR/build/bin/vm"
readonly STATE_DIR="$REPOSITORY_DIR/.state/integration-library-$TARGET_SLUG"
readonly LIBRARY_IMAGE="library/$TARGET"
readonly LOCAL_TAG="$LIBRARY_IMAGE:latest"
readonly MANIFEST_DIGEST_FILE="$STATE_DIR/$TARGET_SLUG.manifest-digest"
install -d -m 0700 "$STATE_DIR"
start_vm_daemon "$VM_BINARY" "$STATE_DIR/vm-daemon.log"
cleanup_library_build() {
  local command_result=$? cleanup_result=0
  trap - EXIT
  if ! stop_vm_daemon; then
    cleanup_result=1
  fi
  if [[ "$command_result" == 0 && "$cleanup_result" != 0 ]]; then
    command_result=$cleanup_result
  fi
  exit "$command_result"
}
trap cleanup_library_build EXIT

if [[ "$ACTION" == build || "$ACTION" == build-push ]]; then
  if [[ -n "$PARENT" ]]; then
    parent_image="library/$PARENT"
    parent_tag="$parent_image:latest"
    "$VM_BINARY" --state-dir "$STATE_DIR" image pull \
      --tag "$parent_tag" "$(remote_library_reference "$parent_image")"
  fi
  "$VM_BINARY" --state-dir "$STATE_DIR" image build -t "$LOCAL_TAG" "$SOURCE_DIR"
fi

layer_output=$("$VM_BINARY" --state-dir "$STATE_DIR" image layers "$LOCAL_TAG")
mapfile -t layers <<<"$layer_output"
if [[ ${#layers[@]} -ne $EXPECTED_LAYERS ]]; then
  printf 'Reusable-library image %s has %s layers; expected %s.\n' \
    "$LOCAL_TAG" "${#layers[@]}" "$EXPECTED_LAYERS" >&2
  exit 1
fi

if [[ "$ACTION" == push || "$ACTION" == build-push ]]; then
  manifest_digest=$("$VM_BINARY" --state-dir "$STATE_DIR" image push \
    "$LOCAL_TAG" "$(remote_library_tag_reference "$LIBRARY_IMAGE")")
  if [[ ! "$manifest_digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
    printf 'Reusable-library publication returned an invalid manifest digest: %s\n' \
      "$manifest_digest" >&2
    exit 1
  fi
  printf '%s\n' "$manifest_digest"
  (umask 077 && printf '%s\n' "$manifest_digest" >"$MANIFEST_DIGEST_FILE")
fi

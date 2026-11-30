#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
: "${VM_INTEGRATION_VM_BINARY:?VM_INTEGRATION_VM_BINARY is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$TEST_DIR/../../.." && pwd)"
readonly VM_BINARY="$VM_INTEGRATION_VM_BINARY"
readonly REGISTRY_BINARY="$REPOSITORY_DIR/build/bin/vm-integration-registry"
readonly REGISTRY_HOST="127.0.0.1:55092"
readonly REGISTRY_REFERENCE="$REGISTRY_HOST/vm/integration-large:acceptance"
readonly REGISTRY_USERNAME="vm-integration"
readonly REGISTRY_PASSWORD="registry-test-password"
readonly PULLED_TAG="integration/registry-transfer/pulled"

vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

expected_hash=$(<"$VM_INTEGRATION_STATE_DIR/expected-image-hash")
expected_manifest=$(<"$VM_INTEGRATION_STATE_DIR/expected-manifest-digest")

local_hash=$(vm image inspect "$REGISTRY_REFERENCE" | python3 -c 'import json, sys; print(json.load(sys.stdin)["hash"])')
if [[ "$local_hash" != "$expected_hash" ]]; then
  printf 'local image inspection returned %s, expected %s\n' "$local_hash" "$expected_hash" >&2
  exit 1
fi

anonymous_status=$(curl -sS --output /dev/null --write-out '%{http_code}' \
  "http://$REGISTRY_HOST/v2/")
if [[ "$anonymous_status" != 401 ]]; then
  printf 'anonymous registry request returned %s, expected 401\n' \
    "$anonymous_status" >&2
  exit 1
fi

inspection=$(printf '%s\n' "$REGISTRY_PASSWORD" \
  | "$REGISTRY_BINARY" inspect \
      --registry "http://$REGISTRY_HOST" \
      --repository vm/integration-large \
      --reference acceptance \
      --username "$REGISTRY_USERNAME" \
      --password-stdin)
readonly EXPECTED_INSPECTION='{"schema":"vm.image/registry/v3","chunkSizeBytes":4294967296,"logicalLayerCount":1,"physicalBlobCount":2,"layers":[{"sizeBytes":4294967297,"blobCount":2}]}'
if [[ "$inspection" != "$EXPECTED_INSPECTION" ]]; then
  printf 'registry inspection was unexpected:\n  expected: %s\n  actual:   %s\n' \
    "$EXPECTED_INSPECTION" "$inspection" >&2
  exit 1
fi

pulled_hash=$(vm image pull --tag "$PULLED_TAG" "$REGISTRY_REFERENCE")
if [[ "$pulled_hash" != "$expected_hash" ]]; then
  printf 'registry pull returned %s, expected %s\n' \
    "$pulled_hash" "$expected_hash" >&2
  exit 1
fi
pulled_layer=$(vm image layers "$PULLED_TAG")
if [[ "$pulled_layer" != "$expected_hash" ]]; then
  printf 'pulled image layer is %s, expected %s\n' \
    "$pulled_layer" "$expected_hash" >&2
  exit 1
fi

printf 'registry-transfer: pulled %s from %s after verifying one logical layer became two v3 blobs.\n' \
  "$expected_hash" "$expected_manifest"

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
: "${VM_INTEGRATION_VM_BINARY:?VM_INTEGRATION_VM_BINARY is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=../../scripts/lib.sh
. "$TEST_DIR/../../scripts/lib.sh"
readonly VM_BINARY="$VM_INTEGRATION_VM_BINARY"
readonly REGISTRY_BINARY="$REPOSITORY_DIR/build/bin/vm-integration-registry"
readonly REGISTRY_PORT=55092
readonly REGISTRY_HOST="127.0.0.1:$REGISTRY_PORT"
readonly REGISTRY_REFERENCE="$REGISTRY_HOST/vm/integration-large:acceptance"
readonly REGISTRY_USERNAME="vm-integration"
readonly REGISTRY_PASSWORD="registry-test-password"
readonly IMAGE_BUILD_DIR="$TEST_DIR/images/large"
readonly LAYER_SIZE_BYTES=4294967297
readonly MINIMUM_FREE_BYTES=$((24 * 1024 * 1024 * 1024))

vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

remove_build_output() {
  rm -rf -- "$IMAGE_BUILD_DIR/output"
}

if [[ "${VM_INTEGRATION_PACKER_LOG:-}" == 1 ]]; then
  export PACKER_LOG=1
fi

test -x "$REGISTRY_BINARY"
install -d -m 0700 "$VM_INTEGRATION_STATE_DIR"
available_bytes=$(df --block-size=1 --output=avail "$VM_INTEGRATION_STATE_DIR" | tail -n 1)
if [[ ! "$available_bytes" =~ ^[[:space:]]*[0-9]+[[:space:]]*$ ]] \
    || ((available_bytes < MINIMUM_FREE_BYTES)); then
  printf 'registry-transfer requires at least %d free bytes; found %s\n' \
    "$MINIMUM_FREE_BYTES" "$available_bytes" >&2
  exit 1
fi

pull_amd64_library_root "$VM_BINARY" "$VM_INTEGRATION_STATE_DIR"
vm stack validate -f "$TEST_DIR/vm.yaml"
vm stack up -f "$TEST_DIR/vm.yaml"

tar -C "$REPOSITORY_DIR" -cf - build/bin/vm-integration-registry \
  | vm shell registry -- tar -C /home/vm -xf -
vm shell registry -- sudo systemd-run \
  --unit=vm-integration-registry \
  --property=Restart=on-failure \
  /home/vm/build/bin/vm-integration-registry \
    --listen 0.0.0.0:5000 \
    --storage /var/lib/vm-integration-registry \
    --username "$REGISTRY_USERNAME" \
    --password "$REGISTRY_PASSWORD"

registry_ready=0
for _ in $(seq 1 120); do
  if curl -fsS --user "$REGISTRY_USERNAME:$REGISTRY_PASSWORD" \
      "http://$REGISTRY_HOST/v2/" >/dev/null; then
    registry_ready=1
    break
  fi
  sleep 1
done
if [[ "$registry_ready" != 1 ]]; then
  printf 'registry-transfer: registry did not become ready on %s\n' \
    "$REGISTRY_HOST" >&2
  exit 1
fi

printf '%s\n' "$REGISTRY_PASSWORD" | vm image login "$REGISTRY_HOST" \
  --username "$REGISTRY_USERNAME" --password-stdin >/dev/null
if printf '%s\n' 'incorrect-test-password' | vm login "$REGISTRY_HOST" \
    --username "$REGISTRY_USERNAME" --password-stdin; then
  printf 'registry-transfer: login accepted an incorrect password\n' >&2
  exit 1
fi

remove_build_output
vm image build -t "$REGISTRY_REFERENCE" \
  --arg "registry_layer_size_bytes=$LAYER_SIZE_BYTES" \
  "$IMAGE_BUILD_DIR"
remove_build_output

expected_hash=$(vm image layers "$REGISTRY_REFERENCE")
if [[ ! "$expected_hash" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  printf 'registry-transfer build returned an invalid image hash: %s\n' \
    "$expected_hash" >&2
  exit 1
fi
if ! manifest_digest=$(vm push "$REGISTRY_REFERENCE"); then
  printf 'registry-transfer: registry journal after failed push follows\n' >&2
  if ! journal=$(vm shell registry -- sudo journalctl \
      --unit vm-integration-registry --no-pager --lines 200); then
    printf 'registry-transfer: registry journal could not be read\n' >&2
  else
    printf '%s\n' "$journal" >&2
  fi
  exit 1
fi
if [[ ! "$manifest_digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  printf 'registry-transfer push returned an invalid manifest digest: %s\n' \
    "$manifest_digest" >&2
  exit 1
fi
printf '%s\n' "$expected_hash" >"$VM_INTEGRATION_STATE_DIR/expected-image-hash"
printf '%s\n' "$manifest_digest" >"$VM_INTEGRATION_STATE_DIR/expected-manifest-digest"
printf 'registry-transfer: published a 4 GiB + 1-byte layer as %s\n' \
  "$manifest_digest"

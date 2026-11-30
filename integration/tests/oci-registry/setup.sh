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
readonly GUEST_DISTRIBUTION_BINARY=/home/vm/build/bin/vm-integration-distribution-registry
readonly GUEST_DISTRIBUTION_DOWNLOADER=/home/vm/integration/tests/oci-registry/download-distribution-registry.sh
readonly REGISTRY_HOST=127.0.0.1:55093

vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

pull_amd64_library_root "$VM_BINARY" "$VM_INTEGRATION_STATE_DIR"
vm stack validate -f "$TEST_DIR/vm.yaml"
vm stack up -f "$TEST_DIR/vm.yaml"

tar -C "$REPOSITORY_DIR" -cf - \
    integration/tests/oci-registry/config.yml \
    integration/tests/oci-registry/download-distribution-registry.sh \
  | vm shell registry -- tar -C /home/vm -xf -
vm shell registry -- sudo apt-get update
vm shell registry -- sudo apt-get install -y --no-install-recommends curl
vm shell registry -- \
  "$GUEST_DISTRIBUTION_DOWNLOADER" "$GUEST_DISTRIBUTION_BINARY"
vm shell registry -- sudo systemd-run \
  --unit=vm-integration-distribution-registry \
  --property=Restart=on-failure \
  --setenv=OTEL_TRACES_EXPORTER=none \
  "$GUEST_DISTRIBUTION_BINARY" \
    serve /home/vm/integration/tests/oci-registry/config.yml

registry_ready=0
for _ in $(seq 1 120); do
  if curl -fsS "http://$REGISTRY_HOST/v2/" >/dev/null; then
    registry_ready=1
    break
  fi
  sleep 1
done
if [[ "$registry_ready" != 1 ]]; then
  printf 'oci-registry: Distribution did not become ready on %s\n' \
    "$REGISTRY_HOST" >&2
  if ! journal=$(vm shell registry -- sudo journalctl \
      --unit vm-integration-distribution-registry --no-pager --lines 200); then
    printf 'oci-registry: Distribution journal could not be read\n' >&2
  else
    printf '%s\n' "$journal" >&2
  fi
  exit 1
fi

printf 'oci-registry: Distribution is ready on %s\n' "$REGISTRY_HOST"

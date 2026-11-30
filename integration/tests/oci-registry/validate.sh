#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
: "${VM_INTEGRATION_VM_BINARY:?VM_INTEGRATION_VM_BINARY is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$TEST_DIR/../../.." && pwd)"
readonly REGISTRY_HOST=127.0.0.1:55093

cd -- "$REPOSITORY_DIR"
VM_OCI_REGISTRY_ADDRESS="$REGISTRY_HOST" \
  go test ./internal/imageartifact \
    -run '^TestOCIRegistryAcceptsVMIAsContainerLayer$' -count=1 -v
VM_OCI_REGISTRY_ADDRESS="$REGISTRY_HOST" \
  go test ./internal/ociregistry \
    -run '^TestServiceV3DistributionRegistry$' -count=1 -v

printf 'oci-registry: legacy OCI layer and split v3 round trips passed against Distribution.\n'

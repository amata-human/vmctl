#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${GITHUB_REF_NAME:?GITHUB_REF_NAME must be the release tag}"
: "${VM_RELEASE_VERSION:?VM_RELEASE_VERSION must be the release version without a leading v}"
readonly OUTPUT_DIR="${OUTPUT_DIR:-dist}"

if [[ ! "$VM_RELEASE_VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+([+-][0-9A-Za-z.-]+)?$ ]]; then
  printf 'Release version is not supported: %s\n' "$VM_RELEASE_VERSION" >&2
  exit 2
fi
if [[ "$GITHUB_REF_NAME" != "v$VM_RELEASE_VERSION" ]]; then
  printf 'Release tag %s does not match version %s.\n' "$GITHUB_REF_NAME" "$VM_RELEASE_VERSION" >&2
  exit 2
fi

assets=(
  "$OUTPUT_DIR/SHA256SUMS"
  "$OUTPUT_DIR/vm-${VM_RELEASE_VERSION}-linux-amd64.tar.gz"
  "$OUTPUT_DIR/vm-${VM_RELEASE_VERSION}-linux-arm64.tar.gz"
)
for asset in "${assets[@]}"; do
  if [[ ! -f "$asset" ]]; then
    printf 'Release asset is missing: %s\n' "$asset" >&2
    exit 1
  fi
done

arguments=(
  release create "$GITHUB_REF_NAME"
  "${assets[@]}"
  --verify-tag
  --title "vm $VM_RELEASE_VERSION"
  --generate-notes
)
if [[ "$VM_RELEASE_VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+- ]]; then
  arguments+=(--prerelease --latest=false)
fi

gh "${arguments[@]}"

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

if [[ $# != 1 ]]; then
  printf 'Usage: %s RUN_ID\n' "$0" >&2
  exit 2
fi

readonly RUN_ID=$1
validate_run_id "$RUN_ID"

readonly RELEASE_DIR="$INTEGRATION_DIR/.work/$RUN_ID/release"
readonly RELEASE_VERSION="${VM_INTEGRATION_RELEASE_VERSION:-1.0.0-integration}"
release_revision="${VM_INTEGRATION_SOURCE_REVISION:-}"
if [[ ! "$release_revision" =~ ^[0-9a-f]{7,64}$ ]]; then
  release_revision="1111111111111111111111111111111111111111"
fi
readonly RELEASE_REVISION="$release_revision"
readonly RELEASE_BUILD_TIME="${VM_INTEGRATION_RELEASE_BUILD_TIME:-2024-01-01T00:00:00Z}"
readonly RELEASE_SOURCE_EPOCH="${VM_INTEGRATION_RELEASE_SOURCE_EPOCH:-1704067200}"

if [[ -e "$RELEASE_DIR" ]]; then
  printf 'Integration release directory already exists: %s\n' "$RELEASE_DIR" >&2
  exit 1
fi

install -d -m 0700 "$(dirname -- "$RELEASE_DIR")"
OUTPUT_DIR="$RELEASE_DIR" \
VERSION="$RELEASE_VERSION" \
REVISION="$RELEASE_REVISION" \
BUILD_TIME="$RELEASE_BUILD_TIME" \
SOURCE_DATE_EPOCH="$RELEASE_SOURCE_EPOCH" \
DIRTY=false \
  "$REPOSITORY_DIR/scripts/build-release.sh"

OUTPUT_DIR="$RELEASE_DIR" \
VERSION="$RELEASE_VERSION" \
REVISION="$RELEASE_REVISION" \
  "$REPOSITORY_DIR/scripts/check-release.sh"

printf 'Prepared release-install candidate in %s\n' "$RELEASE_DIR"

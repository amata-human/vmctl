#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

if [[ $# != 1 || -z "$1" ]]; then
  printf 'usage: %s OUTPUT\n' "${0##*/}" >&2
  exit 2
fi

readonly OUTPUT=$1
readonly VERSION=3.1.1
readonly ARCHIVE="registry_${VERSION}_linux_amd64.tar.gz"
readonly ARCHIVE_SHA256=6f330a3ba9ea1d23a6ee189f449d792595240585bb2f159123d76ac594f70dd8
readonly DOWNLOAD_URL="https://github.com/distribution/distribution/releases/download/v${VERSION}/${ARCHIVE}"
readonly VERSION_FILE="${OUTPUT}.version"

if [[ -x "$OUTPUT" && -f "$VERSION_FILE" ]] \
    && [[ "$(<"$VERSION_FILE")" == "$VERSION" ]]; then
  exit 0
fi

readonly STAGING_DIR="$(mktemp -d)"
cleanup() {
  rm -rf -- "$STAGING_DIR"
}
trap cleanup EXIT

curl --fail --location --show-error --silent --retry 3 \
  --output "$STAGING_DIR/$ARCHIVE" "$DOWNLOAD_URL"
printf '%s  %s\n' "$ARCHIVE_SHA256" "$STAGING_DIR/$ARCHIVE" \
  | sha256sum --check --status
tar -C "$STAGING_DIR" -xzf "$STAGING_DIR/$ARCHIVE" registry
test -x "$STAGING_DIR/registry"

install -d -m 0755 "$(dirname -- "$OUTPUT")"
install -m 0755 "$STAGING_DIR/registry" "$OUTPUT"
printf '%s\n' "$VERSION" >"$VERSION_FILE"

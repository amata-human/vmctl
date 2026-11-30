#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail
export LC_ALL=C

readonly REPOSITORY_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
readonly OUTPUT_DIR="${OUTPUT_DIR:-$REPOSITORY_DIR/dist}"
: "${VERSION:?VERSION must be a semantic version without a leading v}"
: "${REVISION:?REVISION must identify the source revision}"
: "${BUILD_TIME:?BUILD_TIME must be an RFC 3339 UTC timestamp}"
: "${SOURCE_DATE_EPOCH:?SOURCE_DATE_EPOCH must be the source commit time}"
readonly DIRTY="${DIRTY:-false}"

if [[ ! "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+([+-][0-9A-Za-z.-]+)?$ ]]; then
  printf 'VERSION is not a supported semantic version: %s\n' "$VERSION" >&2
  exit 2
fi
if [[ ! "$REVISION" =~ ^[0-9a-f]{7,64}$ ]]; then
  printf 'REVISION must contain 7 to 64 lowercase hexadecimal characters.\n' >&2
  exit 2
fi
if [[ ! "$BUILD_TIME" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]]; then
  printf 'BUILD_TIME must use YYYY-MM-DDTHH:MM:SSZ.\n' >&2
  exit 2
fi
if [[ ! "$SOURCE_DATE_EPOCH" =~ ^[0-9]+$ ]]; then
  printf 'SOURCE_DATE_EPOCH must contain only decimal digits.\n' >&2
  exit 2
fi
if [[ "$DIRTY" != true && "$DIRTY" != false ]]; then
  printf 'DIRTY must be true or false.\n' >&2
  exit 2
fi

for command in go tar gzip sha256sum install mktemp find; do
  if ! command -v "$command" >/dev/null 2>&1; then
    printf 'Required release command is unavailable: %s\n' "$command" >&2
    exit 1
  fi
done

install -d -m 0755 "$OUTPUT_DIR"
if [[ -n "$(find "$OUTPUT_DIR" -mindepth 1 -maxdepth 1 -print -quit)" ]]; then
  printf 'Release output directory must be empty: %s\n' "$OUTPUT_DIR" >&2
  exit 1
fi

work_dir=$(mktemp -d "${TMPDIR:-/tmp}/vm-release.XXXXXX")
cleanup() {
  local status=$?
  trap - EXIT
  rm -rf -- "$work_dir"
  exit "$status"
}
trap cleanup EXIT

readonly package="github.com/NVIDIA/vmctl/internal/buildinfo"
readonly ldflags="-s -w -X ${package}.Version=${VERSION} -X ${package}.Revision=${REVISION} -X ${package}.BuildTime=${BUILD_TIME} -X ${package}.Dirty=${DIRTY}"

for arch in amd64 arm64; do
  archive_root="vm-${VERSION}-linux-${arch}"
  stage="$work_dir/$archive_root"
  archive="$OUTPUT_DIR/$archive_root.tar.gz"
  install -d -m 0755 "$stage"

  printf 'Building vm %s for linux/%s\n' "$VERSION" "$arch"
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
    go -C "$REPOSITORY_DIR" build -buildvcs=false -trimpath -ldflags "$ldflags" \
      -o "$stage/vm" ./cmd/vm
  chmod 0755 "$stage/vm"
  install -m 0644 "$REPOSITORY_DIR/LICENSE" "$stage/LICENSE"
  install -m 0644 "$REPOSITORY_DIR/packaging/release/README.md" "$stage/README.md"

  tar --sort=name --mtime="@${SOURCE_DATE_EPOCH}" --owner=0 --group=0 \
    --numeric-owner -C "$work_dir" -cf "$work_dir/$archive_root.tar" "$archive_root"
  gzip -n -9 <"$work_dir/$archive_root.tar" >"$archive"
done

(
  cd -- "$OUTPUT_DIR"
  sha256sum "vm-${VERSION}-linux-amd64.tar.gz" "vm-${VERSION}-linux-arm64.tar.gz" >SHA256SUMS
)

printf 'Release artifacts written to %s\n' "$OUTPUT_DIR"

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail
export LC_ALL=C

readonly REPOSITORY_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
readonly OUTPUT_DIR="${OUTPUT_DIR:-$REPOSITORY_DIR/dist}"
: "${VERSION:?VERSION must be the release version without a leading v}"
: "${REVISION:?REVISION must identify the source revision}"

for command in go tar sha256sum cmp mktemp find sort; do
  if ! command -v "$command" >/dev/null 2>&1; then
    printf 'Required release verification command is unavailable: %s\n' "$command" >&2
    exit 1
  fi
done

expected=(
  SHA256SUMS
  "vm-${VERSION}-linux-amd64.tar.gz"
  "vm-${VERSION}-linux-arm64.tar.gz"
)
mapfile -t observed < <(find "$OUTPUT_DIR" -mindepth 1 -maxdepth 1 -type f -printf '%f\n' | sort)
if [[ "${observed[*]}" != "${expected[*]}" ]]; then
  printf 'Release output does not contain exactly the expected files.\n' >&2
  printf 'Expected: %s\n' "${expected[*]}" >&2
  printf 'Observed: %s\n' "${observed[*]}" >&2
  exit 1
fi

(
  cd -- "$OUTPUT_DIR"
  sha256sum --check SHA256SUMS
)

work_dir=$(mktemp -d "${TMPDIR:-/tmp}/vm-release-check.XXXXXX")
cleanup() {
  local status=$?
  trap - EXIT
  rm -rf -- "$work_dir"
  exit "$status"
}
trap cleanup EXIT

for arch in amd64 arm64; do
  root="vm-${VERSION}-linux-${arch}"
  archive="$OUTPUT_DIR/$root.tar.gz"
  mapfile -t entries < <(tar -tzf "$archive")
  expected_entries=("$root/" "$root/LICENSE" "$root/README.md" "$root/vm")
  if [[ "${entries[*]}" != "${expected_entries[*]}" ]]; then
    printf 'Archive %s has unexpected contents: %s\n' "$archive" "${entries[*]}" >&2
    exit 1
  fi
  tar -xzf "$archive" -C "$work_dir"
  [[ -x "$work_dir/$root/vm" ]] || { printf 'Archive binary is not executable: %s\n' "$root/vm" >&2; exit 1; }
  cmp "$REPOSITORY_DIR/LICENSE" "$work_dir/$root/LICENSE"
  cmp "$REPOSITORY_DIR/packaging/release/README.md" "$work_dir/$root/README.md"
  build_metadata=$(go version -m "$work_dir/$root/vm")
  [[ "$build_metadata" == *"GOARCH=$arch"* ]] || { printf 'Binary architecture metadata is wrong for %s.\n' "$arch" >&2; exit 1; }
  [[ "$build_metadata" == *"-trimpath=true"* ]] || { printf 'Binary was not built with trimpath: %s\n' "$arch" >&2; exit 1; }
done

version_json=$("$work_dir/vm-${VERSION}-linux-amd64/vm" version --format json)
[[ "$version_json" == *"\"version\":\"$VERSION\""* ]] || { printf 'Binary version metadata is wrong.\n' >&2; exit 1; }
[[ "$version_json" == *"\"revision\":\"$REVISION\""* ]] || { printf 'Binary revision metadata is wrong.\n' >&2; exit 1; }
[[ "$version_json" == *'"dirty":false'* ]] || { printf 'Release binary is marked dirty.\n' >&2; exit 1; }

printf 'Release artifacts for vm %s passed verification.\n' "$VERSION"

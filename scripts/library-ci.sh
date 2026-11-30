#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_DIR="${VM_LIBRARY_CI_REPOSITORY_DIR:-$(cd -- "$SCRIPT_DIR/.." && pwd)}"
readonly LIBRARY_DIR="$REPOSITORY_DIR/library"
readonly CATALOG_TOOL="${VM_LIBRARY_CATALOG_TOOL:-$REPOSITORY_DIR/build/bin/vm-library}"
readonly BUILDER_TOOL="${VM_LIBRARY_BUILDER_TOOL:-$REPOSITORY_DIR/build/bin/library-builder}"

usage() {
  printf 'Usage: %s image-fingerprint <image>\n' "$0" >&2
  printf '       %s test-fingerprint <test>\n' "$0" >&2
}

image_fingerprint() {
  [[ -x "$BUILDER_TOOL" ]] || {
    printf 'Reusable-library build planner is missing: %s\n' "$BUILDER_TOOL" >&2
    printf '  hint: run just build before calculating library input hashes\n' >&2
    return 1
  }
  "$BUILDER_TOOL" --library-dir "$LIBRARY_DIR" node "$1" input-hash
}

append_tree_files() {
  local -n destination=$1
  local directory=$2 file
  [[ -d "$directory" ]] || return
  while IFS= read -r -d '' file; do
    destination+=("$file")
  done < <(find "$directory" -type f -print0)
}

append_required_file() {
  local -n destination=$1
  local file=$2
  if [[ ! -f "$file" ]]; then
    printf 'Reusable-library fingerprint input is missing: %s\n' "$file" >&2
    return 1
  fi
  destination+=("$file")
}

hash_files_and_values() {
  local domain=$1 files_name=$2 values_name=$3
  local -n input_files=$files_name
  local -n input_values=$values_name
  local file relative mode digest value
  local -a sorted_files=()

  mapfile -t sorted_files < <(printf '%s\n' "${input_files[@]}" | LC_ALL=C sort -u)
  {
    printf '%s\0' "$domain"
    for file in "${sorted_files[@]}"; do
      [[ -f "$file" ]] || {
        printf 'Reusable-library fingerprint input is missing: %s\n' "$file" >&2
        return 1
      }
      case "$file" in
        "$REPOSITORY_DIR"/*) relative=${file#"$REPOSITORY_DIR"/} ;;
        *)
          printf 'Reusable-library fingerprint input is outside the repository: %s\n' "$file" >&2
          return 1
          ;;
      esac
      mode=$(stat -c '%a' "$file") || return
      digest=$(sha256sum "$file") || return
      digest=${digest%% *}
      printf 'file\0%s\0%s\0%s\0' "$relative" "$mode" "$digest"
    done
    for value in "${input_values[@]}"; do
      printf 'value\0%s\0' "$value"
    done
  } | sha256sum | awk '{ print $1 }'
}

test_directory() {
  "$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" test "$1" source
}

test_fingerprint() {
  local test=$1 directory image target fingerprint definition test_images after_all workflow
  local -a files=() values=()
  directory=$(test_directory "$test") || return
  append_tree_files files "$directory"
  for file in \
      "$REPOSITORY_DIR/library/run-test.sh" \
      "$REPOSITORY_DIR/library/test-helpers.sh" \
      "$REPOSITORY_DIR/library/process-cleanup.sh" \
      "$REPOSITORY_DIR/library/.Just" \
      "$REPOSITORY_DIR/Justfile" \
      "$REPOSITORY_DIR/scripts/library-ci.sh" \
      "$REPOSITORY_DIR/.github/actions/prep-environment/action.yml"; do
    append_required_file files "$file" || return
  done
  after_all=$("$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" \
    test "$test" after-all) || return
  case "$after_all" in
    true | false) workflow="$REPOSITORY_DIR/.github/workflows/library-acceptance.yml" ;;
    *)
      printf 'Reusable-library test has an invalid after-all value: %s\n' \
        "$after_all" >&2
      return 1
      ;;
  esac
  append_required_file files "$workflow" || return
  definition=$("$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" \
    test "$test" fingerprint-value) || return
  values+=("$definition")
  test_images=$("$CATALOG_TOOL" --repository-dir "$REPOSITORY_DIR" \
    test "$test" images) || return
  while IFS= read -r image; do
    [[ -n "$image" ]] || continue
    case "$image" in
      library/*) target=${image#library/} ;;
      *)
        printf 'Invalid reusable-library test image: %s\n' "$image" >&2
        return 1
        ;;
    esac
    fingerprint=$(image_fingerprint "$target") || return
    values+=("image:$image:$fingerprint")
  done <<<"$test_images"
  hash_files_and_values "vm-library-test-v2:$test" files values
}

case "${1:-}" in
  image-fingerprint)
    [[ $# -eq 2 ]] || { usage; exit 2; }
    image_fingerprint "$2"
    ;;
  test-fingerprint)
    [[ $# -eq 2 ]] || { usage; exit 2; }
    test_fingerprint "$2"
    ;;
  *)
    usage
    exit 2
    ;;
esac

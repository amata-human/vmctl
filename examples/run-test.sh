#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly EXAMPLES_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"

validate_image_checksums() {
  local template checksum_line checksum_count=0
  while IFS= read -r template; do
    while IFS= read -r checksum_line; do
      checksum_count=$((checksum_count + 1))
      if [[ "$checksum_line" == *'var.vm_parent_checksum'* \
          || "$checksum_line" == *'"file:https://'* ]]; then
        continue
      fi
      printf 'Example Packer image uses a fixed external checksum: %s\n' \
        "$template" >&2
      printf '  checksum declaration: %s\n' "$checksum_line" >&2
      printf '  hint: use the source-local checksum manifest or vm_parent_checksum\n' >&2
      return 1
    done < <(grep -E '^[[:space:]]*iso_checksum[[:space:]]*=' "$template" || true)
  done < <(find "$EXAMPLES_DIR" -type f -name 'Image.pkr.hcl' -print | LC_ALL=C sort)
  if (( checksum_count == 0 )); then
    printf 'Example Packer image checksum declarations are missing.\n' >&2
    return 1
  fi
}

validate_state_directory_defaults() {
  local file line pattern status
  local -a forbidden=(
    '$repo_root/.state'
    '$repository_directory/.state'
    '--state-dir .state'
    'repository-local `.state'
    'repository-local state'
  )

  for pattern in "${forbidden[@]}"; do
    while IFS= read -r -d '' file; do
      [[ "$file" != "$EXAMPLES_DIR/run-test.sh" ]] || continue
      status=0
      line=$(grep -Fn -m1 -- "$pattern" "$file") || status=$?
      case "$status" in
        0) ;;
        1) continue ;;
        *) return "$status" ;;
      esac
      printf 'Example selects checkout-local VM state: %s\n' "$file" >&2
      printf '  declaration: %s\n' "${line#*:}" >&2
      printf '  hint: use the default user state directory or VM_STATE_DIR\n' >&2
      return 1
    done < <(find "$EXAMPLES_DIR" -type f \
      \( -name '*.sh' -o -name '*.md' -o -name '.Just' \) -print0)
  done
}

example_test_cases() {
  local script case_dir relative key
  while IFS= read -r script; do
    case_dir=${script%/test.sh}
    relative=${case_dir#"$EXAMPLES_DIR"/}
    key=${relative/\/tests\//\/}
    printf '%s\t%s\n' "$key" "$script"
  done < <(find "$EXAMPLES_DIR" -type f -path '*/tests/*/test.sh' -print | LC_ALL=C sort)
}

list_tests() {
  local key script
  while IFS=$'\t' read -r key script; do
    printf '%s\n' "$key"
  done < <(example_test_cases)
}

validate_catalog() {
  local key script count=0
  declare -A seen_keys=()

  while IFS=$'\t' read -r key script; do
    count=$((count + 1))
    [[ "$key" =~ ^[a-z0-9][a-z0-9./-]*$ && "$key" != *..* ]] || {
      printf 'Invalid example test key: %s\n' "$key" >&2
      return 1
    }
    [[ -z ${seen_keys[$key]+present} ]] || {
      printf 'Duplicate example test key: %s\n' "$key" >&2
      return 1
    }
    seen_keys[$key]=1
    [[ -f "$script" ]] || {
      printf 'Example test script is missing: %s\n' "$script" >&2
      return 1
    }
  done < <(example_test_cases)

  if (( count == 0 )); then
    printf 'No example tests were found under %s.\n' "$EXAMPLES_DIR" >&2
    return 1
  fi
  validate_image_checksums
  validate_state_directory_defaults
}

resolve_test() {
  local requested=$1 key script
  while IFS=$'\t' read -r key script; do
    if [[ "$key" == "$requested" ]]; then
      printf '%s\n' "$script"
      return 0
    fi
  done < <(example_test_cases)

  printf 'Unknown example test: %s\n' "$requested" >&2
  printf 'Available example tests:\n' >&2
  while IFS= read -r key; do
    printf '  %s\n' "$key" >&2
  done < <(list_tests)
  return 2
}

check_test() {
  local script=$1
  bash -n "$script"
}

run_test() {
  local key=$1 script=$2
  check_test "$script"
  printf 'Running example test: %s\n' "$key"
  bash "$script"
}

if [[ ${1:-} == --list ]]; then
  [[ $# -eq 1 ]] || {
    printf 'Usage: %s --list\n' "$0" >&2
    exit 2
  }
  validate_catalog
  list_tests
  exit 0
fi

if [[ ${1:-} != --check && ${1:-} != --test ]]; then
  printf 'Usage: %s --list|--check [test-key|all]|--test [test-key|all]\n' "$0" >&2
  exit 2
fi
if (( $# > 2 )); then
  printf 'Usage: %s --list|--check [test-key|all]|--test [test-key|all]\n' "$0" >&2
  exit 2
fi

readonly ACTION=$1
readonly REQUESTED=${2:-all}
validate_catalog

if [[ "$REQUESTED" == all ]]; then
  while IFS=$'\t' read -r key script; do
    if [[ "$ACTION" == --check ]]; then
      check_test "$script"
    else
      run_test "$key" "$script"
    fi
  done < <(example_test_cases)
else
  test_script=$(resolve_test "$REQUESTED")
  if [[ "$ACTION" == --check ]]; then
    check_test "$test_script"
  else
    run_test "$REQUESTED" "$test_script"
  fi
fi

if [[ "$ACTION" == --check ]]; then
  printf 'Example test definitions are valid: %s\n' "$REQUESTED"
fi

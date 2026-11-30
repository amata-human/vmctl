#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

if (( $# != 2 )); then
  printf 'Usage: %s VM-BINARY REPOSITORY-DIRECTORY\n' "$0" >&2
  exit 2
fi

readonly VM_BINARY=$1
readonly REQUESTED_REPOSITORY_DIRECTORY=$2

if [[ ! -x "$VM_BINARY" ]]; then
  printf 'Integration cleanup could not start\n' >&2
  printf '  expected executable: %s\n' "$VM_BINARY" >&2
  printf "  hint: run 'just build', then retry cleanup\n" >&2
  exit 1
fi

if [[ ! -d "$REQUESTED_REPOSITORY_DIRECTORY" ]]; then
  printf 'Integration cleanup repository is invalid\n' >&2
  printf '  expected directory: %s\n' "$REQUESTED_REPOSITORY_DIRECTORY" >&2
  exit 1
fi

if ! repository_directory=$(realpath -e -- "$REQUESTED_REPOSITORY_DIRECTORY"); then
  printf 'Integration cleanup repository could not be resolved\n' >&2
  printf '  requested directory: %s\n' "$REQUESTED_REPOSITORY_DIRECTORY" >&2
  exit 1
fi
readonly REPOSITORY_DIRECTORY=$repository_directory
readonly INTEGRATION_DIRECTORY="$REPOSITORY_DIRECTORY/integration"
readonly WORK_DIRECTORY="$INTEGRATION_DIRECTORY/.work"
readonly STATE_DIRECTORY="$INTEGRATION_DIRECTORY/.state"

if [[ "$REPOSITORY_DIRECTORY" == / || ! -f "$REPOSITORY_DIRECTORY/Justfile" \
    || ! -d "$INTEGRATION_DIRECTORY" || -L "$INTEGRATION_DIRECTORY" ]]; then
  printf 'Integration cleanup target is unsafe\n' >&2
  printf '  repository directory: %s\n' "$REPOSITORY_DIRECTORY" >&2
  printf '  expected integration directory: %s\n' "$INTEGRATION_DIRECTORY" >&2
  printf '  hint: run cleanup from a vm repository checkout\n' >&2
  exit 1
fi

inventory=$(mktemp)
readonly INVENTORY=$inventory

cleanup_inventory() {
  local status=$?
  trap - EXIT
  if ! rm -f -- "$INVENTORY"; then
    printf 'Integration cleanup inventory could not be removed\n' >&2
    printf '  temporary path: %s\n' "$INVENTORY" >&2
    if (( status == 0 )); then
      status=1
    fi
  fi
  exit "$status"
}
trap cleanup_inventory EXIT

shopt -s globstar nullglob
state_roots=(
  "$STATE_DIRECTORY"
  "$WORK_DIRECTORY"
  "$REPOSITORY_DIRECTORY"/.state/integration-library-*
)
readonly -a state_roots
stack_files=(
  "$INTEGRATION_DIRECTORY"/bases/*/vm.yaml
  "$INTEGRATION_DIRECTORY"/tests/*/*.yaml
  "$REPOSITORY_DIRECTORY"/library/**/vm.yaml
  "$REPOSITORY_DIRECTORY"/examples/**/vm.yaml
  "$REPOSITORY_DIRECTORY"/examples/**/stack.yaml
  "$REPOSITORY_DIRECTORY"/examples/**/*.stack.yaml
)
readonly -a stack_files

for state_root in "${state_roots[@]}"; do
  if [[ -e "$state_root" || -L "$state_root" ]]; then
    if [[ ! -d "$state_root" || -L "$state_root" ]]; then
      printf 'Integration cleanup state root is unsafe\n' >&2
      printf '  expected directory: %s\n' "$state_root" >&2
      printf '  hint: remove the invalid integration state root, then retry cleanup\n' >&2
      exit 1
    fi
    find "$state_root" -type f -name state.db -printf '%h\0' >>"$INVENTORY"
  fi
done

LC_ALL=C sort -z -u -o "$INVENTORY" "$INVENTORY"

clean_catalog() {
  local state_directory=$1 output value id name bridge mtu export_state remainder
  local pair_id local_network remote_network exchange_state stack_file
  local -a values=()
  local -A seen_images=()

  printf 'Resetting integration VM state in %s\n' "$state_directory"

  output=$("$VM_BINARY" --state-dir "$state_directory" ps -a -q)
  while IFS= read -r value; do
    [[ -z "$value" ]] || values+=("$value")
  done <<<"$output"
  for id in "${values[@]}"; do
    "$VM_BINARY" --state-dir "$state_directory" rm --force "$id"
  done

  values=()
  output=$("$VM_BINARY" --state-dir "$state_directory" image list -q)
  while IFS= read -r value; do
    if [[ -n "$value" && ! -v "seen_images[$value]" ]]; then
      values+=("$value")
      seen_images[$value]=1
    fi
  done <<<"$output"
  for id in "${values[@]}"; do
    "$VM_BINARY" --state-dir "$state_directory" image rm --force "$id"
  done

  output=$("$VM_BINARY" --state-dir "$state_directory" network pair list)
  while read -r pair_id local_network remote_network exchange_state remainder; do
    [[ -z "$pair_id" || "$pair_id" == PAIR ]] && continue
    if [[ "$exchange_state" == offer-pending ]]; then
      "$VM_BINARY" --state-dir "$state_directory" network pair cancel "$pair_id"
    else
      "$VM_BINARY" --state-dir "$state_directory" network pair remove "$pair_id"
    fi
  done <<<"$output"

  output=$("$VM_BINARY" --state-dir "$state_directory" network list)
  while read -r id name bridge mtu export_state remainder; do
    [[ -z "$id" || "$id" == ID ]] && continue
    if [[ "$export_state" != - ]]; then
      "$VM_BINARY" --state-dir "$state_directory" network unexport "$id"
    fi
  done <<<"$output"

  for stack_file in "${stack_files[@]}"; do
    VM_INTEGRATION_SSH_AUTHORIZED_KEY="${VM_INTEGRATION_SSH_AUTHORIZED_KEY:-cleanup}" \
      "$VM_BINARY" --state-dir "$state_directory" stack down \
        --force --remove-orphans -f "$stack_file"
  done

  output=$("$VM_BINARY" --state-dir "$state_directory" network link list)
  while read -r id remainder; do
    [[ -z "$id" || "$id" == ID ]] && continue
    "$VM_BINARY" --state-dir "$state_directory" network link remove "$id"
  done <<<"$output"

  output=$("$VM_BINARY" --state-dir "$state_directory" network list)
  while read -r id name bridge mtu export_state remainder; do
    [[ -z "$id" || "$id" == ID ]] && continue
    if [[ "$export_state" != - ]]; then
      "$VM_BINARY" --state-dir "$state_directory" network unexport "$id"
    fi
    "$VM_BINARY" --state-dir "$state_directory" network destroy "$id"
  done <<<"$output"
}

while IFS= read -r -d '' state_directory; do
  clean_catalog "$state_directory"
done <"$INVENTORY"

printf 'Removing integration work and state directories\n'
rm -rf -- "$WORK_DIRECTORY" "$STATE_DIRECTORY"
for state_root in "${state_roots[@]:2}"; do
  printf 'Removing integration library state %s\n' "$state_root"
  rm -rf -- "$state_root"
done

: >"$INVENTORY"
find "$INTEGRATION_DIRECTORY" -name output -print0 >"$INVENTORY"
while IFS= read -r -d '' output_directory; do
  printf 'Removing builder output %s\n' "$output_directory"
  rm -rf -- "$output_directory"
done <"$INVENTORY"

: >"$INVENTORY"
find "$INTEGRATION_DIRECTORY" -name packer-manifest.json -print0 >"$INVENTORY"
while IFS= read -r -d '' manifest; do
  printf 'Removing builder manifest %s\n' "$manifest"
  rm -f -- "$manifest"
done <"$INVENTORY"

printf 'Integration environment was reset.\n'

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly REPOSITORY_DIRECTORY="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
work_root=$(mktemp -d "${TMPDIR:-/tmp}/vm-clean-integration.XXXXXXXX")
readonly WORK_ROOT=$work_root

cleanup() {
  local status=$?
  trap - EXIT
  if ! rm -rf -- "$WORK_ROOT"; then
    printf 'Integration cleanup regression fixture could not be removed: %s\n' \
      "$WORK_ROOT" >&2
    if (( status == 0 )); then
      status=1
    fi
  fi
  exit "$status"
}
trap cleanup EXIT

fail() {
  printf 'Integration cleanup regression failed\n' >&2
  printf '  reason: %s\n' "$1" >&2
  exit 1
}

readonly FIXTURE_REPOSITORY="$WORK_ROOT/repository"
readonly FIXTURE_INTEGRATION="$FIXTURE_REPOSITORY/integration"
readonly FAKE_VM="$WORK_ROOT/vm"
readonly FAKE_VM_LOG="$WORK_ROOT/vm.log"

install -d \
  "$FIXTURE_REPOSITORY/.state/integration-library-fixture" \
  "$FIXTURE_INTEGRATION/.state/run-a" \
  "$FIXTURE_INTEGRATION/.work/run-b/nested-state" \
  "$FIXTURE_INTEGRATION/.work/cache" \
  "$FIXTURE_INTEGRATION/bases/example/output" \
  "$FIXTURE_INTEGRATION/tests/example/images/node/output"
install -m 0755 \
  "$REPOSITORY_DIRECTORY/scripts/testdata/clean-integration-vm" "$FAKE_VM"
touch \
  "$FIXTURE_REPOSITORY/Justfile" \
  "$FIXTURE_REPOSITORY/.state/integration-library-fixture/state.db" \
  "$FIXTURE_INTEGRATION/.state/run-a/state.db" \
  "$FIXTURE_INTEGRATION/.work/run-b/nested-state/state.db" \
  "$FIXTURE_INTEGRATION/.work/cache/archive" \
  "$FIXTURE_INTEGRATION/bases/example/output/disk.qcow2" \
  "$FIXTURE_INTEGRATION/bases/example/packer-manifest.json" \
  "$FIXTURE_INTEGRATION/tests/example/vm.yaml" \
  "$FIXTURE_INTEGRATION/tests/example/images/node/output/disk.qcow2" \
  "$FIXTURE_INTEGRATION/tests/example/images/node/packer-manifest.json" \
  "$FIXTURE_INTEGRATION/source.txt"

if CLEAN_INTEGRATION_VM_LOG="$FAKE_VM_LOG" CLEAN_INTEGRATION_VM_FAIL_DESTROY=1 \
    bash "$REPOSITORY_DIRECTORY/scripts/clean-integration.sh" \
      "$FAKE_VM" "$FIXTURE_REPOSITORY" >/dev/null 2>&1; then
  fail 'an injected managed-runtime cleanup failure was ignored'
fi
[[ -d "$FIXTURE_INTEGRATION/.work" ]] \
  || fail 'work state was removed after managed-runtime cleanup failed'
[[ -d "$FIXTURE_INTEGRATION/.state" ]] \
  || fail 'VM state was removed after managed-runtime cleanup failed'

: >"$FAKE_VM_LOG"
CLEAN_INTEGRATION_VM_LOG="$FAKE_VM_LOG" \
  bash "$REPOSITORY_DIRECTORY/scripts/clean-integration.sh" \
    "$FAKE_VM" "$FIXTURE_REPOSITORY" >/dev/null

[[ ! -e "$FIXTURE_INTEGRATION/.work" ]] \
  || fail 'integration work directory was retained'
[[ ! -e "$FIXTURE_INTEGRATION/.state" ]] \
  || fail 'integration state directory was retained'
[[ ! -e "$FIXTURE_REPOSITORY/.state/integration-library-fixture" ]] \
  || fail 'integration library state was retained'
[[ ! -e "$FIXTURE_INTEGRATION/bases/example/output" ]] \
  || fail 'base builder output was retained'
[[ ! -e "$FIXTURE_INTEGRATION/bases/example/packer-manifest.json" ]] \
  || fail 'base builder manifest was retained'
[[ ! -e "$FIXTURE_INTEGRATION/tests/example/images/node/output" ]] \
  || fail 'test builder output was retained'
[[ ! -e "$FIXTURE_INTEGRATION/tests/example/images/node/packer-manifest.json" ]] \
  || fail 'test builder manifest was retained'
[[ -f "$FIXTURE_INTEGRATION/source.txt" ]] \
  || fail 'integration source content was removed'
[[ -f "$FIXTURE_INTEGRATION/tests/example/vm.yaml" ]] \
  || fail 'integration stack source was removed'

for expected_command in \
  'rm --force machine-id' \
  'image rm --force image-id' \
  'network pair cancel pair-pending' \
  'network pair remove pair-configured' \
  'network link remove link-id' \
  'network unexport network-a' \
  'network destroy network-a' \
  'network destroy network-b'; do
  count=$(grep -F -c -- "| $expected_command" "$FAKE_VM_LOG")
  [[ "$count" == 3 ]] \
    || fail "expected three '$expected_command' invocations, found $count"
done

stack_down_count=$(grep -F -c -- '| stack down --force --remove-orphans -f ' \
  "$FAKE_VM_LOG")
[[ "$stack_down_count" == 3 ]] \
  || fail "expected three forceful stack-down invocations, found $stack_down_count"

image_rm_count=$(grep -F -c -- '| image rm --force image-id' "$FAKE_VM_LOG")
[[ "$image_rm_count" == 3 ]] \
  || fail 'duplicate image identities were not deleted exactly once per catalog'

printf 'Integration cleanup force-resets managed state and removes generated artifacts.\n'

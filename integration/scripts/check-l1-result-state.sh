#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly SCRIPT_DIR
INTEGRATION_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
readonly INTEGRATION_DIR
REPOSITORY_DIR="$(cd -- "$INTEGRATION_DIR/.." && pwd)"
readonly REPOSITORY_DIR

readonly RESULT_BINARY="$REPOSITORY_DIR/build/bin/vm-integration-result"
if [[ ! -x "$RESULT_BINARY" ]]; then
  printf 'L1 result-state check requires %s.\n' "$RESULT_BINARY" >&2
  exit 1
fi

work_root=$(mktemp -d "${TMPDIR:-/tmp}/vm-l1-result-state.XXXXXX")
readonly work_root
cleanup() {
  rm -rf -- "$work_root"
}
trap cleanup EXIT

readonly test_repository="$work_root/repository"
readonly test_integration="$test_repository/integration"
install -d -m 0700 \
  "$test_repository/build/bin" \
  "$test_integration/bases/ubuntu-26.04" \
  "$test_integration/scripts"
cp "$SCRIPT_DIR/run-l1-compat.sh" "$test_integration/scripts/run-l1-compat.sh"
cp "$SCRIPT_DIR/testdata/l1-result-state-lib.sh" "$test_integration/scripts/lib.sh"
cp "$SCRIPT_DIR/testdata/l1-result-state-vm.sh" "$test_repository/build/bin/vm"
chmod 0700 \
  "$test_integration/scripts/run-l1-compat.sh" \
  "$test_repository/build/bin/vm"
ln -s "$RESULT_BINARY" "$test_repository/build/bin/vm-integration-result"
: >"$test_integration/bases/ubuntu-26.04/vm.yaml"

readonly stdout_path="$work_root/stdout"
readonly stderr_path="$work_root/stderr"
set +e
PATH="$test_repository/build/bin:$PATH" \
NVCR_REPOSITORY=nvcr.io/test/vm \
VM_INTEGRATION_TAG=immutable \
VM_INTEGRATION_BASES=ubuntu-26.04 \
VM_INTEGRATION_RUN_ID=l1-result-state \
VM_INTEGRATION_SOURCE_REVISION=test-revision \
  "$test_integration/scripts/run-l1-compat.sh" \
    >"$stdout_path" 2>"$stderr_path"
run_status=$?
set -e

if [[ "$run_status" != 1 ]]; then
  printf 'L1 stack-up failure exited with %s; expected 1.\n' "$run_status" >&2
  exit 1
fi
if [[ "$(<"$stderr_path")" != 'stack startup timed out' ]]; then
  printf 'L1 stack-up failure did not preserve the primary diagnostic.\n' >&2
  printf '  stderr:\n' >&2
  sed 's/^/    /' "$stderr_path" >&2
  exit 1
fi

readonly results_directory="$test_integration/.work/l1-result-state/results"
readonly record_path="$results_directory/ubuntu-26.04--host-compatibility.json"
readonly manifest_path="$results_directory/manifest.json"
for result_path in "$record_path" "$manifest_path"; do
  if [[ ! -f "$result_path" ]]; then
    printf 'L1 stack-up failure did not retain a valid result artifact.\n' >&2
    printf '  expected path: %s\n' "$result_path" >&2
    exit 1
  fi
done
for field in \
    '  "result": "failed",' \
    '  "failedPhase": "l1-start",' \
    '  "cleanupResult": "passed"'; do
  if ! grep -Fxq -- "$field" "$record_path"; then
    printf 'L1 stack-up failure result has an unexpected state.\n' >&2
    printf '  missing field: %s\n' "$field" >&2
    exit 1
  fi
done
if ! grep -Fxq -- '  "result": "failed",' "$manifest_path"; then
  printf 'L1 stack-up failure manifest did not retain the failed run state.\n' >&2
  exit 1
fi

readonly diagnostics_directory="$results_directory/ubuntu-26.04--diagnostics"
for diagnostic in \
    'apparmor.log:AppArmor denial diagnostics' \
    'vm-daemon.log:daemon process diagnostics' \
    'machine.json:machine diagnostics' \
    'serial-console.log:serial console diagnostics' \
    'networks.txt:network diagnostics' \
    'guest-boot.txt:guest boot diagnostics'; do
  diagnostic_name=${diagnostic%%:*}
  expected_content=${diagnostic#*:}
  diagnostic_path="$diagnostics_directory/$diagnostic_name"
  if [[ ! -f "$diagnostic_path" ]]; then
    printf 'L1 stack-up failure did not retain diagnostic output.\n' >&2
    printf '  expected path: %s\n' "$diagnostic_path" >&2
    exit 1
  fi
  if [[ "$(<"$diagnostic_path")" != "$expected_content" ]]; then
    printf 'L1 stack-up diagnostic has unexpected content.\n' >&2
    printf '  diagnostic: %s\n' "$diagnostic_name" >&2
    exit 1
  fi
done

printf 'L1 failed-phase result-state check passed.\n'

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly TEST_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
readonly DEPLOY="$TEST_DIR/../scripts/deploy.sh"

help_output=$($DEPLOY --help)
grep -Fq -- 'usage: deploy.sh <up|down>' <<<"$help_output"
grep -Fq -- 'at least 200 GiB of root space' <<<"$help_output"
grep -Fq -- '--cpus COUNT' <<<"$help_output"
grep -Fq -- '--memory-mib MIB' <<<"$help_output"
grep -Fq -- '--allow-resource-pressure' <<<"$help_output"
grep -Fq -- 'required image is unavailable:' "$DEPLOY"
grep -Fq -- 'ps --columns name,status,cpus,memory' "$DEPLOY"
grep -Fq -- "machine_list=\$(\"\$client\" --state-dir \"\$state_dir\" ps)" "$DEPLOY"
if grep -Fq -- 'image build' "$DEPLOY"; then
  printf '%s\n' 'deploy.sh builds a repository image on the development host' >&2
  exit 1
fi

if "$DEPLOY" up >/dev/null 2>&1; then
  printf '%s\n' 'deploy.sh accepted an incomplete up request' >&2
  exit 1
fi

invalid_output=''
if invalid_output=$("$DEPLOY" up --client /bin/true --state-dir "$TEST_DIR" --cpus 0 2>&1); then
  printf '%s\n' 'deploy.sh accepted a zero CPU request' >&2
  exit 1
fi
grep -Fq -- '--cpus must be a positive integer' <<<"$invalid_output"

if invalid_output=$("$DEPLOY" up --client /bin/true --state-dir "$TEST_DIR" --memory-mib invalid 2>&1); then
  printf '%s\n' 'deploy.sh accepted an invalid memory size' >&2
  exit 1
fi
grep -Fq -- '--memory-mib must be a positive integer' <<<"$invalid_output"

temporary_directory=$(mktemp -d)
cleanup() {
  find "$temporary_directory" -depth -delete
}
trap cleanup EXIT

(
  source "$DEPLOY"
  name='sized-test-host'
  cpus=12
  memory_mib=24576
  for arch in x86_64 aarch64; do
    image_tag=''
    select_host_image "$arch"
    stack_file="$temporary_directory/$arch.yaml"
    write_stack "$arch"
    grep -Fxq 'version: "0.3"' "$stack_file"
    grep -Fxq 'vms:' "$stack_file"
    grep -Fxq '    accelerator: kvm' "$stack_file"
    grep -Fxq '    cpus: 12' "$stack_file"
    grep -Fxq '    memory_mib: 24576' "$stack_file"
  done
  grep -Fxq '    image: library/vmctl-dev-amd64:latest' "$temporary_directory/x86_64.yaml"
  grep -Fxq '    cpu_model: host' "$temporary_directory/x86_64.yaml"
  grep -Fxq '    image: library/vmctl-dev-arm64:latest' "$temporary_directory/aarch64.yaml"
  grep -Fxq '    arch: aarch64' "$temporary_directory/aarch64.yaml"
  grep -Fxq '    cpu_model: host,sve=off' "$temporary_directory/aarch64.yaml"
  grep -Fxq '    machine_type: virt,virtualization=on' "$temporary_directory/aarch64.yaml"
  grep -Fxq '    firmware: /usr/local/lib/vm/qemu/current/share/qemu/edk2-aarch64-code.fd' "$temporary_directory/aarch64.yaml"
  image_tag='custom/dev:current'
  select_host_image aarch64
  write_stack aarch64
  grep -Fxq '    image: custom/dev:current' "$stack_file"
)

(
  source "$DEPLOY"
  state_dir="$temporary_directory"
  name='test-host'
  client=fixture_client
  fixture_client() {
    shift 5 # --state-dir PATH shell NAME --
    case "$1" in
      grep) printf '%s\n' "$cpuinfo" | grep "$2" "$3" ;;
      env) [[ $2 == "EXPECTED_ARCH=$arch" ]] ;;
      *) return 1 ;;
    esac
  }
  arch=x86_64
  for cpuinfo in 'flags: vmx' 'flags: svm'; do verify_guest "$arch"; done
  cpuinfo='flags: sse'
  if (verify_guest "$arch") >/dev/null 2>&1; then
    printf '%s\n' 'accepted an x86_64 guest without VMX or SVM' >&2
    exit 1
  fi
  arch=aarch64
  cpuinfo='Features: fp asimd'
  verify_guest "$arch"
)

machine_list=$(printf '%s\n' \
  'NAME STATUS CPUS MEMORY' \
  'sized-test-host Up 1h 12 24576MiB')
capacity_output=$(
  source "$DEPLOY"
  name='sized-test-host'
  cpus=12
  memory_mib=24576
  state_dir="$temporary_directory"
  allow_resource_pressure=false
  host_capacity "$machine_list"
)
grep -Fq -- 'sized-test-host is already running with 12 CPUs and 24576 MiB memory' <<<"$capacity_output"

legacy_capacity_output=$(
  source "$DEPLOY"
  name='sized-test-host'
  cpus=12
  memory_mib=24576
  state_dir="$temporary_directory"
  allow_resource_pressure=false
  host_capacity "$(printf '%s\n' \
    'ID NAME IMAGE CREATED STATUS HEALTH CPUS MEMORY NETWORKS IPS' \
    'abc123 sized-test-host library/vmctl-dev-amd64:latest 2026-09-03T00:00:00Z Up 1h unknown 12 24576MiB default -')"
)
grep -Fq -- 'sized-test-host is already running with 12 CPUs and 24576 MiB memory' <<<"$legacy_capacity_output"

pressure_output=''
if pressure_output=$(
  {
    source "$DEPLOY"
    name='new-test-host'
    cpus=8
    memory_mib=999999999
    state_dir="$temporary_directory"
    allow_resource_pressure=false
    host_capacity 'NAME STATUS CPUS MEMORY'
  } 2>&1
); then
  printf '%s\n' 'resource guard accepted an unsafe memory request' >&2
  exit 1
fi
grep -Fq -- 'host resource headroom is insufficient' <<<"$pressure_output"

override_output=$(
  {
    source "$DEPLOY"
    name='new-test-host'
    cpus=8
    memory_mib=999999999
    state_dir="$temporary_directory"
    allow_resource_pressure=true
    host_capacity 'NAME STATUS CPUS MEMORY'
  } 2>&1
)
grep -Fq -- 'warning: active VM memory would exceed 70% of host memory' <<<"$override_output"
grep -Fq -- 'resource plan: request=8 CPUs/999999999 MiB' <<<"$override_output"

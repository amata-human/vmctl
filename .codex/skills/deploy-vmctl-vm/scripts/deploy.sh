#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly DEFAULT_CPUS=8
readonly DEFAULT_MEMORY_MIB=16384
readonly MINIMUM_ROOT_BYTES=214748364800
readonly MINIMUM_HOST_RESERVE_MIB=8192
readonly MINIMUM_HOST_DISK_AVAILABLE_MIB=51200
readonly MAX_COMMITTED_MEMORY_PERCENT=70
readonly MAX_COMMITTED_CPU_PERCENT=75

usage() {
  printf '%s\n' \
    'usage: deploy.sh <up|down> --client PATH --state-dir PATH [options]' \
    '' \
    'options:' \
    '  --name NAME                    outer VM name' \
    '  --image-tag TAG                override the native vmctl development image tag' \
    '  --cpus COUNT                   outer VM virtual CPUs (default: 8)' \
    '  --memory-mib MIB               outer VM memory in MiB (default: 16384)' \
    '  --allow-resource-pressure      continue despite host memory or disk pressure' \
    '' \
    'Launch or remove the preprovisioned vmctl development host with at least 200 GiB of root space.'
}

fail() {
  printf 'deploy-vmctl-vm: %s\n' "$1" >&2
  exit 1
}

positive_integer() {
  [[ $1 =~ ^[1-9][0-9]{0,8}$ ]]
}

nonnegative_integer() {
  [[ $1 =~ ^[0-9]{1,9}$ ]]
}

select_host_image() {
  case "$1" in
    x86_64) image_tag=${image_tag:-library/vmctl-dev-amd64:latest} ;;
    aarch64) image_tag=${image_tag:-library/vmctl-dev-arm64:latest} ;;
    *) fail "unsupported KVM host architecture: $1" ;;
  esac
}

write_stack() {
  umask 077
  {
    printf '%s\n' 'version: "0.3"'
    printf 'name: %s-outer\n\n' "$name"
    printf '%s\n' 'vms:'
    printf '  %s:\n' "$name"
    printf '    image: %s\n' "$image_tag"
    printf '%s\n' '    accelerator: kvm'
    if [[ $1 == aarch64 ]]; then
      printf '%s\n' \
        '    arch: aarch64' \
        '    machine_type: virt,virtualization=on' \
        '    cpu_model: host,sve=off' \
        '    firmware: /usr/local/lib/vm/qemu/current/share/qemu/edk2-aarch64-code.fd'
    else
      printf '%s\n' '    cpu_model: host'
    fi
    printf '%s\n' \
      "    cpus: $cpus" \
      "    memory_mib: $memory_mib" \
      '    allow_egress: true' \
      '    wait_ready: true' \
      '    ready_timeout: 10m'
  } >"$stack_file"
}

host_capacity() {
  local machine_list=$1
  local header=${machine_list%%$'\n'*}
  local inventory_layout
  local host_cpus mem_total_mib mem_available_mib disk_available_mib
  local capacity active_cpus active_memory_mib target_active target_cpus target_memory_mib
  local prospective_cpus prospective_memory_mib memory_limit_mib reserve_mib
  local pressure=0

  if ! host_cpus=$(getconf _NPROCESSORS_ONLN); then
    fail 'host CPU capacity could not be determined'
  fi
  if ! mem_total_mib=$(awk '/^MemTotal:/ { print int($2 / 1024); exit }' /proc/meminfo); then
    fail 'host memory capacity could not be determined'
  fi
  if ! mem_available_mib=$(awk '/^MemAvailable:/ { print int($2 / 1024); exit }' /proc/meminfo); then
    fail 'host available memory could not be determined'
  fi
  if ! disk_available_mib=$(df -Pk -- "$state_dir" | awk 'NR == 2 { print int($4 / 1024) }'); then
    fail 'host disk capacity could not be determined'
  fi
  positive_integer "$host_cpus" || fail 'host CPU capacity could not be determined'
  positive_integer "$mem_total_mib" || fail 'host memory capacity could not be determined'
  nonnegative_integer "$mem_available_mib" || fail 'host available memory could not be determined'
  nonnegative_integer "$disk_available_mib" || fail 'host disk capacity could not be determined'
  if [[ $header == NAME* && $header == *STATUS*CPUS*MEMORY* ]]; then
    inventory_layout=selected
  elif [[ $header == ID* && $header == *NAME*STATUS*CPUS*MEMORY*NETWORKS*IPS* ]]; then
    inventory_layout=legacy
  else
    fail 'machine list resource columns could not be determined'
  fi

  if ! capacity=$(awk -v target="$name" -v layout="$inventory_layout" '
      NR == 1 { next }
      {
        # Status text has variable width, so numeric resources are counted
        # from the right in either the selected or pre-columns layout.
        if (layout == "selected") {
          name = $1
          memory = $NF
          cpu = $(NF - 1)
        } else {
          name = $2
          memory = $(NF - 2)
          cpu = $(NF - 3)
        }
        sub(/MiB$/, "", memory)
        if ($0 !~ /[[:space:]]Up[[:space:]]/ || cpu !~ /^[0-9]+$/ || memory !~ /^[0-9]+$/) {
          next
        }
        if (name == target) {
          target_active = 1
          target_cpu = cpu
          target_memory = memory
          next
        }
        active_cpu += cpu
        active_memory += memory
      }
      END {
        print active_cpu + 0, active_memory + 0, target_active + 0, target_cpu + 0, target_memory + 0
      }
    ' <<<"$machine_list"); then
    fail 'running VM resource allocations could not be determined'
  fi
  if ! read -r active_cpus active_memory_mib target_active target_cpus target_memory_mib <<<"$capacity"; then
    fail 'running VM resource allocations could not be determined'
  fi

  if ((target_active)); then
    if ((target_cpus != cpus || target_memory_mib != memory_mib)); then
      fail "running machine $name uses $target_cpus CPUs and $target_memory_mib MiB; run down before changing its resources"
    fi
    printf 'resource plan: %s is already running with %s CPUs and %s MiB memory\n' \
      "$name" "$cpus" "$memory_mib"
    return 0
  fi

  prospective_cpus=$((active_cpus + cpus))
  prospective_memory_mib=$((active_memory_mib + memory_mib))
  memory_limit_mib=$((mem_total_mib * MAX_COMMITTED_MEMORY_PERCENT / 100))
  reserve_mib=$((mem_total_mib * (100 - MAX_COMMITTED_MEMORY_PERCENT) / 100))
  if ((reserve_mib < MINIMUM_HOST_RESERVE_MIB)); then
    reserve_mib=$MINIMUM_HOST_RESERVE_MIB
  fi

  printf 'resource plan: request=%s CPUs/%s MiB, active-after-start=%s CPUs/%s MiB, host=%s CPUs/%s MiB\n' \
    "$cpus" "$memory_mib" "$prospective_cpus" "$prospective_memory_mib" "$host_cpus" "$mem_total_mib"

  if ((prospective_memory_mib > memory_limit_mib)); then
    printf 'warning: active VM memory would exceed %s%% of host memory (%s MiB)\n' \
      "$MAX_COMMITTED_MEMORY_PERCENT" "$memory_limit_mib" >&2
    pressure=1
  fi
  if ((mem_available_mib < memory_mib + reserve_mib)); then
    printf 'warning: host has %s MiB available; the request plus reserve requires %s MiB\n' \
      "$mem_available_mib" "$((memory_mib + reserve_mib))" >&2
    pressure=1
  fi
  if ((disk_available_mib < MINIMUM_HOST_DISK_AVAILABLE_MIB)); then
    printf 'warning: host state filesystem has %s MiB available; expected at least %s MiB\n' \
      "$disk_available_mib" "$MINIMUM_HOST_DISK_AVAILABLE_MIB" >&2
    pressure=1
  fi
  if ((prospective_cpus * 100 > host_cpus * MAX_COMMITTED_CPU_PERCENT)); then
    printf 'warning: active VM CPUs would exceed %s%% of the host CPU count; nested workloads may contend\n' \
      "$MAX_COMMITTED_CPU_PERCENT" >&2
  fi
  if ((pressure)) && [[ $allow_resource_pressure != true ]]; then
    fail 'host resource headroom is insufficient; stop unused VMs, lower the request, or explicitly use --allow-resource-pressure'
  fi
}

main() {
  [[ $# -gt 0 ]] || { usage >&2; exit 2; }
  if [[ $1 == -h || $1 == --help ]]; then
    usage
    exit 0
  fi
  action=$1
  shift

  client=''
  state_dir=''
  name='agent-vmctl-nested'
  image_tag=''
  cpus=$DEFAULT_CPUS
  memory_mib=$DEFAULT_MEMORY_MIB
  allow_resource_pressure=false

  while [[ $# -gt 0 ]]; do
    case "$1" in
      --client)
        [[ $# -ge 2 ]] || fail '--client requires a path'
        client=$2
        shift 2
        ;;
      --state-dir)
        [[ $# -ge 2 ]] || fail '--state-dir requires a path'
        state_dir=$2
        shift 2
        ;;
      --name)
        [[ $# -ge 2 ]] || fail '--name requires a value'
        name=$2
        shift 2
        ;;
      --image-tag)
        [[ $# -ge 2 ]] || fail '--image-tag requires a value'
        [[ $2 =~ ^[a-zA-Z0-9][a-zA-Z0-9_./:+-]*$ ]] || fail 'image tag contains unsupported characters'
        image_tag=$2
        shift 2
        ;;
      --cpus)
        [[ $# -ge 2 ]] || fail '--cpus requires a count'
        cpus=$2
        shift 2
        ;;
      --memory-mib)
        [[ $# -ge 2 ]] || fail '--memory-mib requires a value'
        memory_mib=$2
        shift 2
        ;;
      --allow-resource-pressure)
        allow_resource_pressure=true
        shift
        ;;
      -h|--help)
        usage
        exit 0
        ;;
      *)
        fail "unknown argument: $1"
        ;;
    esac
  done

  [[ $action == up || $action == down ]] || fail "unknown action: $action"
  [[ -n $client ]] || fail '--client is required'
  [[ -n $state_dir ]] || fail '--state-dir is required'
  [[ $client == /* ]] || fail '--client must be an absolute path'
  [[ $state_dir == /* ]] || fail '--state-dir must be an absolute path'
  [[ -x $client ]] || fail "client is not executable: $client"
  [[ $name =~ ^[a-zA-Z0-9][a-zA-Z0-9_.-]*$ ]] || fail 'name contains unsupported characters'
  positive_integer "$cpus" || fail '--cpus must be a positive integer'
  positive_integer "$memory_mib" || fail '--memory-mib must be a positive integer'

  deploy_dir="$state_dir/deploy-vmctl-vm"
  stack_file="$deploy_dir/$name.yaml"
  install -d -m 0700 -- "$deploy_dir"

  if ! command -v flock >/dev/null 2>&1; then
    fail 'flock is required to coordinate resource allocation between agents'
  fi
  if ! exec {resource_lock_fd}>"$deploy_dir/resource.lock"; then
    fail "resource lock could not be opened: $deploy_dir/resource.lock"
  fi
  if ! flock "$resource_lock_fd"; then
    fail "resource lock could not be acquired: $deploy_dir/resource.lock"
  fi

  if [[ $action == down ]]; then
    [[ -f $stack_file ]] || fail "stack file was not found: $stack_file"
    "$client" --state-dir "$state_dir" stack down --force -f "$stack_file"
    exit 0
  fi

  [[ -c /dev/kvm ]] || fail '/dev/kvm is unavailable on the host'
  [[ -r /dev/kvm && -w /dev/kvm ]] || fail '/dev/kvm is not readable and writable on the host'
  host_arch=$(uname -m)
  select_host_image "$host_arch"

  # This also verifies that the selected client can communicate with the daemon.
  if ! ps_help=$("$client" ps --help); then
    fail 'machine list capabilities could not be determined'
  fi
  if grep -Fq -- '--columns' <<<"$ps_help"; then
    machine_list=$("$client" --state-dir "$state_dir" ps --columns name,status,cpus,memory)
  else
    machine_list=$("$client" --state-dir "$state_dir" ps)
  fi
  host_capacity "$machine_list"
  image_list=$("$client" --state-dir "$state_dir" image list)
  if ! awk -v tag="$image_tag" 'NR > 1 && $2 == tag { found = 1 } END { exit !found }' <<<"$image_list"; then
    fail "required image is unavailable: $image_tag; build or pull it into the host daemon catalog, then retry"
  fi

  write_stack "$host_arch"
  "$client" --state-dir "$state_dir" stack validate -f "$stack_file"
  "$client" --state-dir "$state_dir" stack up -f "$stack_file"

  verify_guest "$host_arch"

  printf 'outer VM ready from %s: %s\nstack file: %s\nresources: %s CPUs, %s MiB memory\n' \
    "$image_tag" "$name" "$stack_file" "$cpus" "$memory_mib"
}

verify_guest() {
  local guest=("$client" --state-dir "$state_dir" shell "$name" --)
  if [[ $1 == x86_64 ]]; then
    "${guest[@]}" grep -Eq '(^|[[:space:]])(vmx|svm)([[:space:]]|$)' /proc/cpuinfo ||
      fail 'could not verify VMX or SVM in the outer x86_64 guest'
  fi
  "${guest[@]}" env EXPECTED_ARCH="$1" MINIMUM_ROOT_BYTES="$MINIMUM_ROOT_BYTES" sh -ceu '
      . /etc/os-release
      test "$ID" = ubuntu
      test "$VERSION_ID" = 26.04
      test "$(uname -m)" = "$EXPECTED_ARCH"
      test -c /dev/kvm
      test -r /dev/kvm
      test -w /dev/kvm
      test -c /dev/vhost-vsock
      test -r /dev/vhost-vsock
      test -w /dev/vhost-vsock
      command -v go
      command -v just
      command -v rg
      command -v vm
      test -f /var/lib/vmctl-dev/doctor-passed
      vm doctor >/dev/null
      set -- $(df -B1 --output=size /)
      root_bytes=$2
      test "$root_bytes" -ge "$MINIMUM_ROOT_BYTES"
    '
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  main "$@"
fi

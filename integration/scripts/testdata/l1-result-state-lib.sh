#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

readonly INTEGRATION_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$INTEGRATION_DIR/.." && pwd)"
readonly DEFAULT_INTEGRATION_BASES=ubuntu-26.04

require_file() {
  [[ -f "$1" ]]
}

validate_base_selection() {
  :
}

validate_run_id() {
  :
}

host_acceleration() {
  printf 'tcg\n'
}

remote_l1_reference() {
  printf 'nvcr.io/test/vm/base-%s:immutable\n' "$1"
}

local_l1_tag() {
  printf 'base-%s\n' "$1"
}

ensure_vm_identity() {
  install -d -m 0700 "$1/ssh"
  printf 'test-public-key\n' >"$1/ssh/identity.pub"
}

start_vm_daemon() {
  :
}

stop_vm_daemon() {
  :
}

integration_bases() {
  printf 'ubuntu-26.04\n'
}

require_command() {
  command -v "$1" >/dev/null
}

prepare_l1_runtime() {
  L1_RUNTIME_DIR=$(mktemp -d)
}

remove_vm_runtime_directory() {
  rmdir -- "$1"
}

capture_vm_runtime_diagnostics() {
  install -d -m 0700 "$1" || return
  printf 'daemon process diagnostics\n' > "$1/vm-daemon.log"
}

sudo() {
  if [[ "$1" == -n && "$2" == journalctl ]]; then
    printf 'AppArmor denial diagnostics\n'
    return
  fi
  printf 'Unexpected privileged diagnostic command.\n' >&2
  return 97
}

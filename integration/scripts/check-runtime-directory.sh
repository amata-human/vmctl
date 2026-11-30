#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

readonly VM_BINARY="$REPOSITORY_DIR/build/bin/vm"
RUNTIME_DIRECTORY=""
RUNTIME_PARENT_ROOT=""
LONG_RUNTIME_PARENT=""

cleanup_runtime_check() {
  local status=$?
  trap - EXIT
  stop_vm_daemon
  if [[ -n "$RUNTIME_DIRECTORY" ]] \
      && ! remove_vm_runtime_directory "$RUNTIME_DIRECTORY"; then
    status=1
  fi
  if [[ -n "$LONG_RUNTIME_PARENT" && -d "$LONG_RUNTIME_PARENT" ]] \
      && ! rmdir -- "$LONG_RUNTIME_PARENT"; then
    status=1
  fi
  if [[ -n "$RUNTIME_PARENT_ROOT" && -d "$RUNTIME_PARENT_ROOT" ]] \
      && ! rmdir -- "$RUNTIME_PARENT_ROOT"; then
    status=1
  fi
  exit "$status"
}
trap cleanup_runtime_check EXIT

RUNTIME_PARENT_ROOT="$(mktemp -d /tmp/vm-l0-test.XXXXXXXX)"
LONG_RUNTIME_PARENT="$RUNTIME_PARENT_ROOT/$(printf 'long-workspace-%.0s' {1..8})"
install -d -m 0700 "$LONG_RUNTIME_PARENT"
overlong_socket="$LONG_RUNTIME_PARENT/vm-l0.XXXXXXXX/vm/daemon.sock"
if ((${#overlong_socket} <= 107)); then
  printf 'Runtime path regression fixture is not overlong: %s\n' \
    "$overlong_socket" >&2
  exit 1
fi

RUNTIME_DIRECTORY="$(TMPDIR="$LONG_RUNTIME_PARENT" create_vm_runtime_directory)"
export XDG_RUNTIME_DIR="$RUNTIME_DIRECTORY"
socket_path="$XDG_RUNTIME_DIR/vm/daemon.sock"
if ((${#socket_path} > 107)); then
  printf 'Selected VM daemon socket path is overlong: %s\n' "$socket_path" >&2
  exit 1
fi

start_vm_daemon "$VM_BINARY" "$RUNTIME_DIRECTORY/vm-daemon.log"
if [[ ! -S "$socket_path" ]]; then
  printf 'VM daemon socket was not created: %s\n' "$socket_path" >&2
  exit 1
fi

printf 'VM runtime directory path check passed.\n'

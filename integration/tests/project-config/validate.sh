#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
: "${XDG_CONFIG_HOME:?XDG_CONFIG_HOME is required}"
readonly PROJECT_DIR="$VM_INTEGRATION_STATE_DIR/project"
readonly STATE_DIR="$PROJECT_DIR/.state"
readonly CONFIGURED_STATE_DIR="$PROJECT_DIR/configured-state"
readonly REGISTRY="$XDG_CONFIG_HOME/vm/daemon-state-dirs.json"

if [[ ! -f "$STATE_DIR/state.db" ]]; then
  printf 'project-config: explicit state directory was not initialized: %s\n' \
    "$STATE_DIR" >&2
  exit 1
fi
if [[ -e "$CONFIGURED_STATE_DIR/state.db" ]]; then
  printf 'project-config: project configuration overrode the explicit state directory.\n' >&2
  exit 1
fi
if [[ ! -f "$REGISTRY" ]]; then
  printf 'project-config: daemon state registry was not created: %s\n' \
    "$REGISTRY" >&2
  exit 1
fi

registration=$(awk -v directory="$STATE_DIR" '
  index($0, "\"directory\": \"" directory "\"") { found = 1 }
  found { print }
  found && index($0, "\"log_level\"") { exit }
' "$REGISTRY")
if [[ "$registration" != *'"log_level": "debug"'* ]]; then
  printf 'project-config: daemon did not register the checked-in debug log level.\n' >&2
  printf '  state directory: %s\n' "$STATE_DIR" >&2
  printf '  registration:\n%s\n' "$registration" >&2
  exit 1
fi

printf 'Explicit state selection loaded the checked-in project configuration.\n'

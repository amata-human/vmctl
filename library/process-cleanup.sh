#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

wait_for_library_test_process() {
  local pid=$1 label=$2 expected=$3 wait_status=0
  if wait "$pid"; then
    wait_status=0
  else
    wait_status=$?
  fi
  case "$expected:$wait_status" in
    graceful:0 | graceful:143 | forced:0 | forced:137 | forced:143) return 0 ;;
  esac
  printf '%s exited with status %s during cleanup.\n' "$label" "$wait_status" >&2
  return 1
}

stop_library_test_process() {
  local pid=$1 label=$2 timeout_seconds=${3:-10} attempt
  if [[ ! "$pid" =~ ^[1-9][0-9]*$ ]]; then
    printf '%s has an invalid process ID: %s\n' "$label" "$pid" >&2
    return 1
  fi
  if [[ ! "$timeout_seconds" =~ ^[1-9][0-9]*$ ]]; then
    printf '%s has an invalid SIGTERM timeout: %s\n' "$label" "$timeout_seconds" >&2
    return 1
  fi

  if ! kill -TERM "$pid" 2>/dev/null; then
    if kill -0 "$pid" 2>/dev/null; then
      printf '%s could not be stopped with SIGTERM.\n' "$label" >&2
      return 1
    fi
    wait_for_library_test_process "$pid" "$label" graceful
    # Bash 5.2 can make a bare return inherit the incoming EXIT-trap status.
    return $?
  fi

  for ((attempt = 0; attempt < timeout_seconds * 10; attempt++)); do
    if ! kill -0 "$pid" 2>/dev/null; then
      wait_for_library_test_process "$pid" "$label" graceful
      return $?
    fi
    if ! sleep 0.1; then
      printf '%s SIGTERM wait was interrupted.\n' "$label" >&2
      return 1
    fi
  done

  printf 'warning: %s did not exit within %ss after SIGTERM; sending SIGKILL.\n' \
    "$label" "$timeout_seconds" >&2
  if ! kill -KILL "$pid" 2>/dev/null; then
    if kill -0 "$pid" 2>/dev/null; then
      printf '%s could not be stopped with SIGKILL.\n' "$label" >&2
      return 1
    fi
    wait_for_library_test_process "$pid" "$label" graceful
    return $?
  fi
  wait_for_library_test_process "$pid" "$label" forced
}

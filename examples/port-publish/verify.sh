#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu

example_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$example_dir/../.." && pwd)
VM_BIN=${VM_BIN:-$repo_root/build/bin/vm}
expected='vm port publishing reached nginx'

"$VM_BIN" publish list publish-nginx

attempt=0
while [ "$attempt" -lt 30 ]; do
  body=$(curl --fail --silent --show-error --max-time 2 http://127.0.0.1:8888/ 2>/dev/null || true)
  if [ "$body" = "$expected" ]; then
    printf '%s\n' "$body"
    exit 0
  fi
  attempt=$((attempt + 1))
  sleep 1
done

printf 'expected %s from http://127.0.0.1:8888/\n' "$expected" >&2
exit 1

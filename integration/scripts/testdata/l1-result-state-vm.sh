#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

if [[ "${1:-}" == --state-dir ]]; then
  shift 2
fi

case "${1:-} ${2:-}" in
  'version --format')
    printf '{"version":"test","revision":"test","dirty":false}\n'
    ;;
  'image pull')
    printf 'sha256:test-image\n'
    ;;
  'stack up')
    printf 'stack startup timed out\n' >&2
    exit 19
    ;;
  'inspect l1')
    printf 'machine diagnostics\n'
    ;;
  'logs l1')
    printf 'serial console diagnostics\n'
    ;;
  'network list')
    printf 'network diagnostics\n'
    ;;
  'shell l1')
    printf 'guest boot diagnostics\n'
    ;;
  'stack down')
    ;;
  *)
    printf 'unexpected test vm invocation:' >&2
    printf ' %q' "$@" >&2
    printf '\n' >&2
    exit 97
    ;;
esac

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

if [[ -c /dev/kvm && -r /dev/kvm && -w /dev/kvm ]]; then
  exit 0
fi

printf 'Library image build requires usable KVM.\n' >&2
printf '  expected device: /dev/kvm\n' >&2
printf '  hint: run the build on a host where /dev/kvm is present and readable and writable by the current user\n' >&2
exit 1

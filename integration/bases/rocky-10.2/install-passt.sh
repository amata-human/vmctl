#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail

# vmctl owns this required release, including the guest NAT ACK fix.
# Build the pinned source release with the host libc and CPU architecture.
curl --fail --location --retry 3 --connect-timeout 15 --max-time 60 --output source.tar.xz \
  https://archive.ubuntu.com/ubuntu/pool/universe/p/passt/passt_0.0~git20260120.386b5f5.orig.tar.xz
expected=cc0a86b0ac28e1e5b2a4243bcf7fa84b14dd91c7dc883a78896060111e12d105
actual=$(sha256sum source.tar.xz)
actual=${actual%% *}
if [[ "$actual" != "$expected" ]]; then
  printf 'passt source checksum did not match\n  expected SHA-256: %s\n  actual SHA-256: %s\n' "$expected" "$actual" >&2
  exit 1
fi
mkdir source
tar -xJf source.tar.xz --strip-components=1 -C source
make -C source VERSION="$PASST_VERSION" passt
install -m 0755 source/passt passt

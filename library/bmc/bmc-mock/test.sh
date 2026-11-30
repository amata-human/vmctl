#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
. "$script_dir/source.env"

for command_name in cargo curl patch sha256sum tar; do
  command -v "$command_name" >/dev/null 2>&1 || {
    echo "required command is unavailable: $command_name" >&2
    exit 1
  }
done

work_dir=$(mktemp -d /tmp/vm-bmc-mock-test.XXXXXX)
[ -n "$work_dir" ] || {
  echo "could not create bmc-mock test directory" >&2
  exit 1
}
cleanup_dir=$work_dir
trap 'rm -rf -- "$cleanup_dir"' EXIT HUP INT TERM

archive=$work_dir/infra-controller.tar.gz
curl --fail --location --silent --show-error \
  "$BMC_MOCK_UPSTREAM_ARCHIVE_URL" \
  --output "$archive"
printf '%s  %s\n' "$BMC_MOCK_UPSTREAM_ARCHIVE_SHA256" "$archive" | \
  sha256sum --check
tar -xzf "$archive" -C "$work_dir"

source_dir=$work_dir/infra-controller-$BMC_MOCK_UPSTREAM_COMMIT
for patch_file in \
  persistent-libvirt-boot-order.patch \
  once-libvirt-boot-override.patch \
  dpu-config-media.patch \
  boot-once-virtual-media.patch \
  hpe-warm-reset.patch; do
  patch --batch --fuzz=0 --directory "$source_dir" -p1 \
    <"$script_dir/$patch_file"
done
# Compile the library-owned behavior regressions inside the upstream crate so
# they can exercise its private backend without changing production exports.
cp "$script_dir/tests/contracts.rs" "$source_dir/crates/bmc-mock/src/libvirt/vm_patch_audit.rs"
printf '\n#[cfg(test)]\nmod vm_patch_audit;\n' >>"$source_dir/crates/bmc-mock/src/libvirt/mod.rs"
cat "$script_dir/tests/command_line.rs" >>"$source_dir/crates/bmc-mock/src/command_line.rs"
(
  cd -- "$source_dir"
  if command -v ipmitool >/dev/null 2>&1; then
    cargo test --locked -p bmc-mock
  else
    echo "warning: ipmitool is unavailable; skipping the upstream real-ipmitool integration" >&2
    cargo test --locked -p bmc-mock -- --skip real_ipmitool_resets_chassis
  fi
)

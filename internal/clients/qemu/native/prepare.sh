#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail

# Build preparation only; never launch QEMU outside vm.
if [[ $# -lt 1 || $# -gt 5 ]]; then
    echo 'usage: prepare.sh INSTALL-PREFIX [SOURCE-URL] [QMP-WHEEL-URL] [SOURCE-SHA256] [QMP-WHEEL-SHA256]' >&2
    exit 2
fi
prefix=$(realpath -m "$1")
script_dir=$(cd -- "$(dirname -- "$0")" && pwd)
work=$(mktemp -d)
cleanup() {
    local result=$?
    trap - EXIT
    if ! rm -rf -- "$work"; then
        echo "Could not remove native QEMU build directory: $work" >&2
        result=1
    fi
    exit "$result"
}
trap cleanup EXIT
curl --fail --location --retry 3 --output "$work/qemu.tar.xz" \
    "${2:-https://download.qemu.org/qemu-11.1.0.tar.xz}"
printf '%s  %s\n' \
    "${4:-6ee1d1a61f68212476b27108c26da5f449dc09b626d42f8279ba0dc2e08fa858}" \
    "$work/qemu.tar.xz" | sha256sum --check --status
tar -xJf "$work/qemu.tar.xz" -C "$work"
# QEMU's configure step requires its separately released Python QMP tooling.
# Stage the pinned wheel externally so configure can keep downloads disabled.
wheel="$work/qemu-11.1.0/python/wheels/qemu_qmp-0.0.6-py3-none-any.whl"
curl --fail --location --retry 3 --output "$wheel" \
    "${3:-https://files.pythonhosted.org/packages/47/8e/0d41329b82879ee1d4b522566c6d06368119650f8143168f3c3edf2a8afe/qemu_qmp-0.0.6-py3-none-any.whl}"
printf '%s  %s\n' \
    "${5:-5d7c5af0e9de427696e3bf72e333965c3a697929f77f6b7ddc30c989fc7b539b}" \
    "$wheel" | sha256sum --check --status
bash "$script_dir/build.sh" "$work/qemu-11.1.0" "$prefix"
printf 'Native QEMU build prepared for %s.\n' "$prefix"

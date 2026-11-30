#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu

trap 'printf "%s\n" "VM-GUEST-ENV/1 ERROR" >/dev/ttyAMA0' EXIT
. /etc/vm/environment
/usr/local/libexec/vm-library-authorize-key

while IFS= read -r component; do
    [ -n "$component" ] || continue
    entrypoint="/usr/local/libexec/vm-library/$component/configure"
    if "$entrypoint"; then
        continue
    else
        component_status=$?
    fi
    printf 'library component configuration failed: %s\n' "$component" >&2
    exit "$component_status"
done </etc/vm-library/components

printf "%s\n" "VM-GUEST-ENV/1 READY" >/dev/ttyAMA0
trap - EXIT

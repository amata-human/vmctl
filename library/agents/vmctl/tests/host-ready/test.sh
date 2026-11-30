#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_LIBRARY_TEST_VM_BINARY:?VM_LIBRARY_TEST_VM_BINARY is required}"
: "${VM_LIBRARY_TEST_STATE_DIR:?VM_LIBRARY_TEST_STATE_DIR is required}"
: "${VM_LIBRARY_TEST_HELPERS:?VM_LIBRARY_TEST_HELPERS is required}"
: "${VM_LIBRARY_VMCTL_DEV_SHA256:?VM_LIBRARY_VMCTL_DEV_SHA256 is required}"

# shellcheck source=/dev/null
. "$VM_LIBRARY_TEST_HELPERS"

vm() {
  "$VM_LIBRARY_TEST_VM_BINARY" --state-dir "$VM_LIBRARY_TEST_STATE_DIR" "$@"
}

readonly MINIMUM_ROOT_BYTES=214748364800

library_test_task 'validate vmctl development image layers' \
  validate_library_image_layers library/vmctl-dev-amd64:latest 2 'vmctl development image'
library_test_task 'wait for vmctl development SSH-over-vsock service' \
  wait_for_guest_service vmctl-dev sshd-vsock.socket
library_test_task 'validate vmctl development host' vm shell vmctl-dev -- \
  env EXPECTED_VM_SHA256="$VM_LIBRARY_VMCTL_DEV_SHA256" MINIMUM_ROOT_BYTES="$MINIMUM_ROOT_BYTES" \
  sh -ceu '
    . /etc/os-release
    test "$VERSION_ID" = 26.04
    test "$(uname -m)" = x86_64
    test -r /dev/kvm && test -w /dev/kvm
    test -r /dev/vhost-vsock && test -w /dev/vhost-vsock
    grep -Eq "(^|[[:space:]])(vmx|svm)([[:space:]]|$)" /proc/cpuinfo
    set -- $(df -B1 --output=size /)
    test "$2" -ge "$MINIMUM_ROOT_BYTES"
    command -v go
    command -v cc
    test -x /usr/local/lib/vm/go/current/go/bin/go
    command -v just
    command -v rg
    command -v vm
    id -nG | tr " " "\n" | grep -Fxq kvm
    test "$(sha256sum /usr/local/bin/vm | sed "s/ .*//")" = "$EXPECTED_VM_SHA256"
    test -f /var/lib/vmctl-dev/doctor-passed
    vm doctor
  '

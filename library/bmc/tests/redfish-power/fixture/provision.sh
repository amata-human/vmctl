#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly FIXTURE_IMAGE=localhost/vm-library/bmc-mock:acceptance
readonly ROOTFS=/tmp/vm-library-bmc-rootfs
readonly ROOTFS_ARCHIVE=/tmp/vm-library-bmc-rootfs.tar

cloud-init status --wait
install -d -m 0755 "$ROOTFS/usr/local/bin" "$ROOTFS/usr/local/libexec"
install -m 0755 /tmp/vm-library-redfish "$ROOTFS/usr/local/bin/bmc-mock"
tar -C "$ROOTFS" -cf "$ROOTFS_ARCHIVE" .
podman import \
  --change 'ENTRYPOINT ["/usr/local/bin/bmc-mock"]' \
  "$ROOTFS_ARCHIVE" "$FIXTURE_IMAGE" >/dev/null
podman image exists "$FIXTURE_IMAGE"
install -m 0755 /tmp/vm-first-boot /usr/local/libexec/vm-first-boot
rm -rf -- "$ROOTFS" "$ROOTFS_ARCHIVE"

cloud-init clean --logs
rm -f /var/lib/dbus/machine-id
truncate -s 0 /etc/machine-id

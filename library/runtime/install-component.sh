#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu

: "${VM_LIBRARY_IMAGE:?VM_LIBRARY_IMAGE is required}"
: "${VM_LIBRARY_COMPONENT:?VM_LIBRARY_COMPONENT is required}"

cloud-init status --wait
chmod 0700 /tmp/vm-component-install
VM_LIBRARY_COMPONENT_DIR=/tmp /tmp/vm-component-install

install -d -m 0755 \
    /etc/vm-library \
    "/usr/local/libexec/vm-library/$VM_LIBRARY_COMPONENT"
install -m 0755 /tmp/vm-component-configure \
    "/usr/local/libexec/vm-library/$VM_LIBRARY_COMPONENT/configure"
if [ -f /tmp/vm-component-netplan ]; then
    install -m 0644 /tmp/vm-component-netplan \
        "/usr/local/libexec/vm-library/$VM_LIBRARY_COMPONENT/netplan.yaml.tmpl"
fi
install -m 0755 /tmp/vm-library-first-boot \
    /usr/local/libexec/vm-first-boot
install -m 0644 /tmp/vm-guest-environment.service \
    /etc/systemd/system/vm-guest-environment.service
printf '%s\n' "$VM_LIBRARY_IMAGE" >/etc/vm-library/image
printf '%s\n' "$VM_LIBRARY_COMPONENT" >/etc/vm-library/components
systemctl daemon-reload
systemctl enable vm-guest-environment.service >/dev/null

cloud-init clean --logs
rm -f /var/lib/dbus/machine-id
truncate -s 0 /etc/machine-id

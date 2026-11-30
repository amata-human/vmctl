#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu

. /etc/vm/environment
: "${PXE_CIDR:?PXE_CIDR is required}"
: "${VM_SSH_AUTHORIZED_KEY:?VM_SSH_AUTHORIZED_KEY is required}"

validate_interface() {
    case "$1" in
        ""|*[!A-Za-z0-9_.-]*)
            printf 'PXE interface name is invalid: %s\n' "$1" >&2
            return 1
            ;;
    esac
    if [ ! -d "/sys/class/net/$1" ]; then
        printf 'PXE interface was not found: %s\n' "$1" >&2
        return 1
    fi
}

if [ -s /run/vm-library-network-internal ]; then
    interface=$(cat /run/vm-library-network-internal)
else
    interface=${PXE_INTERFACE:-$(ip -o link show | awk -F': ' '$2 != "lo" {sub(/@.*/, "", $2); print $2; exit}')}
fi
validate_interface "$interface"
network_values=$(python3 - "$PXE_CIDR" "${PXE_ADDRESS:-}" "${PXE_GATEWAY:-}" "${PXE_DNS_SERVER:-}" <<'PYTHON'
import ipaddress
import shlex
import sys

network = ipaddress.ip_network(sys.argv[1], strict=True)
if network.version != 4 or network.num_addresses < 16:
    raise SystemExit("PXE_CIDR must be an IPv4 network with at least 16 addresses")
address = ipaddress.ip_interface(sys.argv[2] or f"{network.network_address + 2}/{network.prefixlen}")
gateway = ipaddress.ip_address(sys.argv[3] or str(network.network_address + 1))
dns = ipaddress.ip_address(sys.argv[4] or str(network.network_address + 3))
if address.version != 4 or address.network != network:
    raise SystemExit("PXE_ADDRESS must be an IPv4 interface inside PXE_CIDR")
if address.ip in (network.network_address, network.broadcast_address):
    raise SystemExit("PXE_ADDRESS must be a usable host address")
if gateway.version != 4 or gateway not in network or gateway in (network.network_address, network.broadcast_address):
    raise SystemExit("PXE_GATEWAY must be a usable IPv4 address inside PXE_CIDR")
if dns.version != 4:
    raise SystemExit("PXE_DNS_SERVER must be an IPv4 address")
values = {
    "PXE_ADDRESS": str(address),
    "PXE_SERVER": str(address.ip),
    "PXE_GATEWAY": str(gateway),
    "PXE_DNS_SERVER": str(dns),
}
for name, value in values.items():
    print(f"{name}={shlex.quote(value)}")
PYTHON
)
eval "$network_values"

template=/usr/local/libexec/vm-library/network--pxe/netplan.yaml.tmpl
rendered=$(mktemp /run/vm-library-pxe-netplan.XXXXXXXX)
cleanup_rendered() {
    rm -f "$rendered"
}
trap cleanup_rendered EXIT
sed \
    -e "s|{{PXE_INTERFACE}}|$interface|g" \
    -e "s|{{PXE_ADDRESS}}|$PXE_ADDRESS|g" \
    -e "s|{{PXE_GATEWAY}}|$PXE_GATEWAY|g" \
    -e "s|{{PXE_DNS_SERVER}}|$PXE_DNS_SERVER|g" \
    "$template" >"$rendered"
if grep -Fq '{{' "$rendered"; then
    printf 'PXE netplan template contains unresolved markers.\n' >&2
    exit 1
fi
install -d -m 0755 /etc/netplan
install -m 0600 "$rendered" /etc/netplan/90-vm-library-pxe.yaml
rm -f /etc/netplan/50-vm-library.yaml
netplan generate
netplan apply
cleanup_rendered
trap - EXIT

cat >/srv/tftp/boot.ipxe <<IPXE
#!ipxe
dhcp
kernel http://${PXE_SERVER}/vmlinuz initrd=initrd ip=dhcp url=http://${PXE_SERVER}/ubuntu-26.04-live-server-amd64.iso autoinstall ds=nocloud-net;s=http://${PXE_SERVER}/autoinstall/
initrd http://${PXE_SERVER}/initrd
boot
IPXE

cat >/srv/http/autoinstall/user-data <<AUTOINSTALL
#cloud-config
autoinstall:
  version: 1
  locale: en_US.UTF-8
  keyboard:
    layout: us
  source:
    id: ubuntu-server-minimal
  apt:
    mirror-selection:
      primary:
        - uri: http://${PXE_SERVER}/ubuntu
          arches: [arm64]
    fallback: offline-install
    geoip: false
  storage:
    layout:
      name: direct
  identity:
    hostname: workload
    username: vm
    password: "\$6\$vm-v0\$5Iyvbze6YM6qgWvnh1f3h1Ej6dC49HOOQxV77zdIsbLMojYcdsGo/NkfSW3FB5NTvntGaRfHyFEsQmfpTtEMr."
  ssh:
    install-server: true
    allow-pw: false
    authorized-keys:
      - ${VM_SSH_AUTHORIZED_KEY}
  user-data:
    disable_root: true
    ssh_pwauth: false
    write_files:
      - path: /etc/sudoers.d/90-vm
        owner: root:root
        permissions: '0440'
        content: |
          vm ALL=(ALL) NOPASSWD:ALL
    runcmd:
      - |
          set -eu
          printf "%s\n" "VM-GUEST-ENV/1 READY" >/dev/ttyAMA0
  shutdown: reboot
AUTOINSTALL
touch /srv/http/autoinstall/meta-data /srv/http/autoinstall/network-config /srv/http/autoinstall/vendor-data
systemctl restart nginx tftpd-hpa

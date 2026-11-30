#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu

. /etc/vm/environment
: "${DHCP_CIDR:?DHCP_CIDR is required}"

validate_interface() {
    case "$1" in
        ""|*[!A-Za-z0-9_.-]*)
            printf 'DHCP interface name is invalid: %s\n' "$1" >&2
            return 1
            ;;
    esac
    if [ ! -d "/sys/class/net/$1" ]; then
        printf 'DHCP interface was not found: %s\n' "$1" >&2
        return 1
    fi
}

if [ -s /run/vm-library-network-internal ]; then
    interface=$(cat /run/vm-library-network-internal)
else
    interface=${DHCP_INTERFACE:-$(ip -o link show | awk -F': ' '$2 != "lo" {sub(/@.*/, "", $2); print $2; exit}')}
fi
validate_interface "$interface"

network_values=$(python3 - \
    "$DHCP_CIDR" \
    "${DHCP_ADDRESS:-}" \
    "${DHCP_ROUTER:-}" \
    "${DHCP_DNS_SERVER:-}" \
    "${DHCP_UPSTREAM_DNS_SERVER:-}" \
    "${DHCP_BOOT_SERVER:-}" <<'PYTHON'
import ipaddress
import shlex
import sys

network = ipaddress.ip_network(sys.argv[1], strict=True)
if network.version != 4 or network.num_addresses < 16:
    raise SystemExit("DHCP_CIDR must be an IPv4 network with at least 16 addresses")
address = ipaddress.ip_interface(sys.argv[2] or f"{network.network_address + 3}/{network.prefixlen}")
router = ipaddress.ip_address(sys.argv[3] or str(network.network_address + 1))
dns = ipaddress.ip_address(sys.argv[4] or str(address.ip))
upstream_dns = ipaddress.ip_address(sys.argv[5] or str(router))
boot_server = ipaddress.ip_address(sys.argv[6] or str(network.network_address + 2))
if address.version != 4 or address.network != network:
    raise SystemExit("DHCP_ADDRESS must be an IPv4 interface inside DHCP_CIDR")
if address.ip in (network.network_address, network.broadcast_address):
    raise SystemExit("DHCP_ADDRESS must be a usable host address")
if router.version != 4 or router not in network or router in (network.network_address, network.broadcast_address):
    raise SystemExit("DHCP_ROUTER must be a usable IPv4 address inside DHCP_CIDR")
for name, value in (
    ("DHCP_DNS_SERVER", dns),
    ("DHCP_UPSTREAM_DNS_SERVER", upstream_dns),
    ("DHCP_BOOT_SERVER", boot_server),
):
    if value.version != 4:
        raise SystemExit(f"{name} must be an IPv4 address")
values = {
    "DHCP_ADDRESS": str(address),
    "DHCP_ROUTER": str(router),
    "DHCP_DNS_SERVER": str(dns),
    "DHCP_UPSTREAM_DNS_SERVER": str(upstream_dns),
    "DHCP_BOOT_SERVER": str(boot_server),
    "DHCP_RANGE_START": str(network.network_address + 10),
    "DHCP_RANGE_END": str(network.broadcast_address - 2),
    "DHCP_NETMASK": str(network.netmask),
}
for name, value in values.items():
    print(f"{name}={shlex.quote(value)}")
PYTHON
)
eval "$network_values"

template=/usr/local/libexec/vm-library/network--dhcp/netplan.yaml.tmpl
rendered=$(mktemp /run/vm-library-dhcp-netplan.XXXXXXXX)
cleanup_rendered() {
    rm -f "$rendered"
}
trap cleanup_rendered EXIT
sed \
    -e "s|{{DHCP_INTERFACE}}|$interface|g" \
    -e "s|{{DHCP_ADDRESS}}|$DHCP_ADDRESS|g" \
    -e "s|{{DHCP_ROUTER}}|$DHCP_ROUTER|g" \
    -e "s|{{DHCP_UPSTREAM_DNS_SERVER}}|$DHCP_UPSTREAM_DNS_SERVER|g" \
    "$template" >"$rendered"
if grep -Fq '{{' "$rendered"; then
    printf 'DHCP netplan template contains unresolved markers.\n' >&2
    exit 1
fi
install -d -m 0755 /etc/netplan
install -m 0600 "$rendered" /etc/netplan/90-vm-library-dhcp.yaml
rm -f /etc/netplan/50-vm-library.yaml
netplan generate
netplan apply
cleanup_rendered
trap - EXIT

cat >/etc/dnsmasq.d/vm.conf <<DNSMASQ
interface=$interface
bind-interfaces
dhcp-authoritative
dhcp-range=$DHCP_RANGE_START,$DHCP_RANGE_END,$DHCP_NETMASK,12h
dhcp-option=option:router,$DHCP_ROUTER
dhcp-option=option:dns-server,$DHCP_DNS_SERVER
server=$DHCP_UPSTREAM_DNS_SERVER
dhcp-boot=boot.ipxe,pxe-server,$DHCP_BOOT_SERVER
DNSMASQ
dnsmasq --test
systemctl restart dnsmasq

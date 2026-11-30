#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu

. /etc/vm/environment
: "${NAT_CIDR:?NAT_CIDR is required}"

validate_interface() {
    case "$1" in
        ""|*[!A-Za-z0-9_.-]*)
            printf 'NAT interface name is invalid: %s\n' "$1" >&2
            return 1
            ;;
    esac
    if [ ! -d "/sys/class/net/$1" ]; then
        printf 'NAT interface was not found: %s\n' "$1" >&2
        return 1
    fi
}

uplink=${NAT_UPLINK_INTERFACE:-$(ip -4 route show default | awk '{print $5; exit}')}
internal=${NAT_INTERNAL_INTERFACE:-$(ip -o link show | awk -F': ' -v uplink="$uplink" '$2 != "lo" {sub(/@.*/, "", $2); if ($2 != uplink) {print $2; exit}}')}
if [ -z "$uplink" ]; then
    uplink=$(ip -o link show | awk -F': ' -v internal="$internal" '$2 != "lo" {sub(/@.*/, "", $2); if ($2 != internal) {print $2; exit}}')
fi
validate_interface "$internal"
validate_interface "$uplink"
test "$internal" != "$uplink"
printf '%s\n' "$internal" >/run/vm-library-network-internal

network_values=$(python3 - "$NAT_CIDR" "${NAT_ADDRESS:-}" <<'PYTHON'
import ipaddress
import shlex
import sys

network = ipaddress.ip_network(sys.argv[1], strict=True)
if network.version != 4 or network.num_addresses < 4:
    raise SystemExit("NAT_CIDR must be an IPv4 network with at least 4 addresses")
value = sys.argv[2] or f"{network.network_address + 1}/{network.prefixlen}"
address = ipaddress.ip_interface(value)
if address.version != 4 or address.network != network:
    raise SystemExit("NAT_ADDRESS must be an IPv4 interface inside NAT_CIDR")
if address.ip in (network.network_address, network.broadcast_address):
    raise SystemExit("NAT_ADDRESS must be a usable host address")
print(f"NAT_ADDRESS={shlex.quote(str(address))}")
PYTHON
)
eval "$network_values"

template=/usr/local/libexec/vm-library/network--nat/netplan.yaml.tmpl
rendered=$(mktemp /run/vm-library-nat-netplan.XXXXXXXX)
cleanup_rendered() {
    rm -f "$rendered"
}
trap cleanup_rendered EXIT
sed \
    -e "s|{{NAT_UPLINK_INTERFACE}}|$uplink|g" \
    -e "s|{{NAT_INTERNAL_INTERFACE}}|$internal|g" \
    -e "s|{{NAT_ADDRESS}}|$NAT_ADDRESS|g" \
    "$template" >"$rendered"
if grep -Fq '{{' "$rendered"; then
    printf 'NAT netplan template contains unresolved markers.\n' >&2
    exit 1
fi
install -d -m 0755 /etc/netplan
install -m 0600 "$rendered" /etc/netplan/90-vm-library-nat.yaml
rm -f /etc/netplan/50-vm-library.yaml
netplan generate
netplan apply
cleanup_rendered
trap - EXIT

resolver_address=${NAT_ADDRESS%/*}
install -d -m 0755 /etc/systemd/resolved.conf.d
cat >/etc/systemd/resolved.conf.d/vm-internal.conf <<RESOLVED
[Resolve]
DNSStubListenerExtra=$resolver_address
RESOLVED
systemctl restart systemd-resolved
sysctl -w net.ipv4.ip_forward=1 >/dev/null
cat >/etc/nftables.conf <<NFT
table inet vm_nat {
  chain postrouting {
    type nat hook postrouting priority srcnat; policy accept;
    oifname "$uplink" masquerade
  }
}
NFT
nft -c -f /etc/nftables.conf
systemctl restart nftables

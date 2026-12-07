#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu

. /etc/vm/environment
: "${PXE_CIDR:?PXE_CIDR is required}"

if [ -s /run/vm-library-network-internal ]; then
  interface=$(cat /run/vm-library-network-internal)
else
  interface=${PXE_INTERFACE:-$(ip -o link show | awk -F': ' '$2 != "lo" {sub(/@.*/, "", $2); print $2; exit}')}
fi
case "$interface" in
  ''|*[!A-Za-z0-9_.-]*) printf 'command-pxe interface is invalid: %s\n' "$interface" >&2; exit 1 ;;
esac
[ -d "/sys/class/net/$interface" ] || {
  printf 'command-pxe interface was not found: %s\n' "$interface" >&2
  exit 1
}
uplink=$(ip -o link show | awk -F': ' -v internal="$interface" '
  $2 != "lo" {
    sub(/@.*/, "", $2)
    if ($2 != internal) { print $2; exit }
  }
')
case "$uplink" in
  ''|*[!A-Za-z0-9_.-]*) printf 'command-pxe uplink is invalid: %s\n' "$uplink" >&2; exit 1 ;;
esac
[ -d "/sys/class/net/$uplink" ] || {
  printf 'command-pxe uplink was not found: %s\n' "$uplink" >&2
  exit 1
}

network_values=$(python3 - "$PXE_CIDR" "${PXE_ADDRESS:-}" <<'PYTHON'
import ipaddress
import shlex
import sys

network = ipaddress.ip_network(sys.argv[1], strict=True)
address = ipaddress.ip_interface(sys.argv[2] or f"{network.network_address + 2}/{network.prefixlen}")
if network.version != 4 or network.num_addresses < 16 or address.network != network:
    raise SystemExit("command-pxe requires a usable IPv4 PXE network")
values = {
    "PXE_ADDRESS": str(address),
    "PXE_SERVER": str(address.ip),
    "DHCP_RANGE_START": str(network.network_address + 10),
    "DHCP_RANGE_END": str(network.broadcast_address - 2),
    "DHCP_NETMASK": str(network.netmask),
}
for name, value in values.items():
    print(f"{name}={shlex.quote(value)}")
PYTHON
)
eval "$network_values"

cat >/etc/netplan/90-vm-library-pxe.yaml <<NETPLAN
network:
  version: 2
  ethernets:
    command-pxe-internal:
      match:
        name: "$interface"
      dhcp4: false
      dhcp6: false
      addresses:
        - "$PXE_ADDRESS"
      optional: true
    command-pxe-uplink:
      match:
        name: "$uplink"
      dhcp4: true
      dhcp6: false
      optional: true
NETPLAN
netplan generate
netplan apply

sysctl -w net.ipv4.ip_forward=1 >/dev/null
cat >/etc/nftables.conf <<NFTABLES
table inet command_pxe_nat {
  chain postrouting {
    type nat hook postrouting priority srcnat; policy accept;
    oifname "$uplink" masquerade
  }
}
NFTABLES
nft -c -f /etc/nftables.conf
systemctl restart nftables

boot_file=boot.ipxe
if [ "$(uname -m)" = aarch64 ]; then
  boot_file=grubnetaa64.efi
  install -d /srv/tftp/grub
  cat >/srv/tftp/grub/grub.cfg <<GRUB
set timeout=0
menuentry 'Install Ubuntu arm64' {
  linux (http,$PXE_SERVER)/vmlinuz console=ttyAMA0 ip=dhcp url=http://$PXE_SERVER/ubuntu-26.04-live-server-arm64.iso cloud-config-url=/dev/null autoinstall ds=nocloud-net\;s=http://$PXE_SERVER/autoinstall/
  initrd (http,$PXE_SERVER)/initrd
}
GRUB
fi
boot_script=/srv/tftp/boot.ipxe
if ! grep -Fq 'console=ttyS0,115200n8' "$boot_script"; then
  sed -i '/^kernel / s/ autoinstall / console=ttyS0,115200n8 autoinstall /' "$boot_script"
fi
if ! grep -Fq 'cloud-config-url=/dev/null' "$boot_script"; then
  sed -i '/^kernel / s/ autoinstall / cloud-config-url=\/dev\/null autoinstall /' "$boot_script"
fi
grep -Fq 'console=ttyS0,115200n8' "$boot_script" || {
  printf 'command-pxe serial console argument could not be rendered\n' >&2
  exit 1
}
grep -Fq 'cloud-config-url=/dev/null' "$boot_script" || {
  printf 'command-pxe cloud-init URL override could not be rendered\n' >&2
  exit 1
}

cat >/etc/dnsmasq.d/command-pxe.conf <<DNSMASQ
interface=$interface
bind-interfaces
dhcp-authoritative
dhcp-range=$DHCP_RANGE_START,$DHCP_RANGE_END,$DHCP_NETMASK,12h
dhcp-host=02:00:00:78:00:03,10.78.0.3
dhcp-option=option:router,$PXE_SERVER
dhcp-option=option:dns-server,$PXE_SERVER
dhcp-boot=$boot_file,command-pxe-tower,$PXE_SERVER
DNSMASQ

autoinstall=/srv/http/autoinstall/user-data
rendered=$(mktemp /run/command-pxe-autoinstall.XXXXXXXX)
cleanup_rendered() {
  rm -f "$rendered"
}
trap cleanup_rendered EXIT
awk '
  /^    runcmd:$/ && !inserted {
    print "      - path: /etc/command-pxe-image"
    print "        owner: root:root"
    print "        permissions: \0470444\047"
    print "        content: |"
    print "          command-pxe-network-installed"
    inserted = 1
  }
  { print }
  END { if (!inserted) exit 2 }
' "$autoinstall" >"$rendered"
grep -Fq command-pxe-network-installed "$rendered" || {
  printf 'command-pxe autoinstall marker could not be rendered\n' >&2
  exit 1
}
install -m 0644 "$rendered" "$autoinstall"
cleanup_rendered
trap - EXIT

dnsmasq --test
systemctl restart dnsmasq nginx tftpd-hpa

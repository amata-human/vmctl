# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu
ip addr flush dev enp1s0 scope global
ip link add br-mss type bridge
ip link set enp1s0 master br-mss
ip link set enp1s0 up
ip netns add client
ip link add veth-br type veth peer name eth0 netns client
ip link set veth-br master br-mss
ip link set veth-br mtu 1300 up
ip link set br-mss mtu 1300 up
ip -n client link set lo up
ip -n client link set eth0 mtu 1300 up
ip -n client addr add 10.78.0.2/24 dev eth0
ip -n client route add default via 10.78.0.1
ethtool -K enp1s0 gro off gso off tso off
ethtool -K veth-br gro off gso off tso off
ip netns exec client ethtool -K eth0 gro off gso off tso off
ip -d link show
ip -n client addr show

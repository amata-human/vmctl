# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu
ip link set enp1s0 down
ip link set enp1s0 name dpu1
ip link set dpu1 up
ip addr replace 10.78.0.1/24 dev dpu1
ethtool -K enp0s4 gro off gso off tso off
ethtool -K dpu1 gro off gso off tso off

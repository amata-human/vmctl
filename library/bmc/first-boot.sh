#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -eu
/usr/local/libexec/vm-library-authorize-key
# The guest environment hook runs at every deployment boot. Do not enable the
# unit independently: derived images finish role/network setup before starting it.
systemctl start vm-bmc-mock.service

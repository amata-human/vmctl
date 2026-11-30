#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu

/usr/local/libexec/vm-library-authorize-key
systemctl enable --now vm-bmc-mock.service

#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
setsid sleep 300 </dev/null >/dev/null 2>&1 &
printf '%s\n' "$!" > "$1"
exit "${2:-0}"

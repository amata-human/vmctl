#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu

repo_root=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
"$repo_root/scripts/require-library-kvm.sh"

vm image build -t library/ubuntu-26.04-amd64:latest \
  library/roots/ubuntu-26.04-amd64/build &&
  vm stack up --build -f examples/simple-pxe/vm.yaml &&
  vm shell workload -- true &&
  echo "four-VM PXE stack and installed workload verified"

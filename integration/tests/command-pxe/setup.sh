#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=../../scripts/lib.sh
. "$TEST_DIR/../../scripts/lib.sh"
readonly VM_BINARY="${VM_INTEGRATION_VM_BINARY:-/usr/local/bin/vm}"
readonly REDFISH_BINARY="$REPOSITORY_DIR/build/bin/vm-integration-command-pxe-redfish"

if [[ "${VM_INTEGRATION_PACKER_LOG:-}" == 1 ]]; then
  export PACKER_LOG=1
fi

install -d -m 0700 "$VM_INTEGRATION_STATE_DIR"
fixture_dir=$TEST_DIR
arch=amd64
pxe_image=pxe
if [[ "$(uname -m)" == aarch64 ]]; then
  arch=arm64
  pxe_image=pxe-arm64
  fixture_dir="$VM_INTEGRATION_STATE_DIR/command-pxe-arm64"
  mkdir -p "$fixture_dir"
  cp "$TEST_DIR/vm-arm64.yaml" "$fixture_dir/vm.yaml"
  cp -R "$TEST_DIR/images" "$fixture_dir/"
  for role in tower target bmc; do
    cp "$TEST_DIR/arm64/$role/Image.pkr.hcl" "$fixture_dir/images/$role/"
  done
  if ! "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" image layers library/ubuntu-26.04-arm64:latest >/dev/null 2>&1; then
    # The shared root recipe also supports emulated builds. Native KVM on
    # Spark requires the host CPU rather than its emulated Cortex-A72.
    root_context="$fixture_dir/root"
    mkdir -p "$root_context"
    cp -R "$REPOSITORY_DIR/library/roots/ubuntu-26.04-arm64/build/." "$root_context/"
    cp "$REPOSITORY_DIR/library/roots/ubuntu-26.04-arm64/"{first-boot,provision}.sh "$root_context/"
    sed -i 's|"../first-boot.sh"|"first-boot.sh"|;s|"../provision.sh"|"provision.sh"|' "$root_context/Image.pkr.hcl"
    sed -i 's/cpu_model  *= "cortex-a72"/cpu_model = "host"\n  accelerator = "kvm"/' "$root_context/Image.pkr.hcl"
    "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" image build -t library/ubuntu-26.04-arm64:latest "$root_context"
  fi
else
  pull_amd64_library_root "$VM_BINARY" "$VM_INTEGRATION_STATE_DIR"
fi
"$REPOSITORY_DIR/scripts/build-local-library.sh" \
  "$VM_BINARY" "$VM_INTEGRATION_STATE_DIR" "$pxe_image"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build \
  -o "$REDFISH_BINARY" \
  ./integration/tests/command-pxe/cmd/redfish
if [[ "$arch" == arm64 ]]; then
  install -m 0755 "$REDFISH_BINARY" "$fixture_dir/images/bmc/command-pxe-redfish"
  install -m 0755 "$REPOSITORY_DIR/build/bin/vm-bmc-virsh" "$fixture_dir/images/bmc/"
fi
export PKR_VAR_command_pxe_redfish_binary="$REDFISH_BINARY"
export PKR_VAR_bmc_virsh_binary="$REPOSITORY_DIR/build/bin/vm-bmc-virsh"
"$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" \
  stack validate -f "$fixture_dir/vm.yaml"
"$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" \
  stack up --build -f "$fixture_dir/vm.yaml"

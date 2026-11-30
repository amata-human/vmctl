#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
: "${VM_INTEGRATION_VM_BINARY:?VM_INTEGRATION_VM_BINARY is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$TEST_DIR/../../.." && pwd)"
readonly VM_BINARY="$VM_INTEGRATION_VM_BINARY"
readonly EXAMPLE_DIR=/home/vm/examples/k8s-vm-runtime

outer_vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

install -d -m 0700 "$VM_INTEGRATION_STATE_DIR"
outer_vm stack validate -f "$TEST_DIR/vm.yaml"
outer_vm stack up -f "$TEST_DIR/vm.yaml"
outer_vm shell kube-host -- sh -ceu '
  . /etc/os-release
  test "$ID" = ubuntu
  test "$VERSION_ID" = 24.04
'

tar -C "$REPOSITORY_DIR" \
  --exclude='*/output' \
  --exclude='*/output/*' \
  -cf - \
  build/bin/vm examples/k8s-vm-runtime library \
  | outer_vm shell kube-host -- tar -C /home/vm -xf -

outer_vm shell kube-host -- sh -ceu '
  test -c /dev/vhost-vsock
  if test -c /dev/kvm; then
    grep -Eq "(vmx|svm)" /proc/cpuinfo
  else
    printf "k8s-vm-runtime: nested KVM is unavailable; using QEMU software emulation.\n" >&2
  fi

  sudo install -m 0755 /home/vm/build/bin/vm /usr/local/bin/vm

  sudo apt-get update
  sudo env DEBIAN_FRONTEND=noninteractive apt-get install -y \
    --no-install-recommends docker.io snapd
  sudo systemctl enable --now docker snapd.socket

  if ! command -v microk8s >/dev/null 2>&1; then
    sudo snap install microk8s --classic --channel=latest/stable
  fi
  sudo microk8s status --wait-ready
  sudo microk8s enable dns
  sudo microk8s enable hostpath-storage
  sudo microk8s enable community
  sudo microk8s enable multus
  sudo microk8s status --wait-ready
  sudo microk8s kubectl wait \
    --for=condition=Established \
    customresourcedefinition/network-attachment-definitions.k8s.cni.cncf.io \
    --timeout=5m
'

outer_vm shell kube-host -- \
  env VM_BIN=/usr/local/bin/vm "$EXAMPLE_DIR/setup-node.sh"
outer_vm shell kube-host -- \
  env VM_BIN=/usr/local/bin/vm "$EXAMPLE_DIR/build-image.sh"
outer_vm shell kube-host -- \
  env KUBE_SUDO=1 "$EXAMPLE_DIR/up.sh"

printf 'k8s-vm-runtime: installed MicroK8s and started the example runtime pod.\n'

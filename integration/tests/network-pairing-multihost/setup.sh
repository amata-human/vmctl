#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
: "${VM_INTEGRATION_VM_BINARY:?VM_INTEGRATION_VM_BINARY is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$TEST_DIR/../../.." && pwd)"
readonly VM_BINARY="$VM_INTEGRATION_VM_BINARY"
readonly NESTED_STATE="/home/vm/integration/.state/network-pairing-multihost"
readonly IMAGE_TAG="integration/network-pairing-multihost/node"

outer_vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

nested_vm() {
  local machine=$1
  shift
  outer_vm shell "$machine" -- /usr/local/bin/vm \
    --state-dir "$NESTED_STATE" "$@"
}

configure_address() {
  local machine=$1 mac=$2 address=$3
  outer_vm shell "$machine" -- sh -ceu '
    wanted=$(printf "%s" "$1" | tr "A-F" "a-f")
    interface=""
    for address_file in /sys/class/net/*/address; do
      [ "$(cat "$address_file")" = "$wanted" ] || continue
      interface=$(basename "$(dirname "$address_file")")
      break
    done
    test -n "$interface"
    sudo ip address flush dev "$interface"
    sudo ip address add "$2" dev "$interface"
    sudo ip link set dev "$interface" up
  ' -- "$mac" "$address"
}

ensure_nested_identity() {
  local machine=$1
  outer_vm shell "$machine" -- sh -ceu '
    identity_dir="$1/ssh"
    if [ -f "$identity_dir/identity" ] && [ -f "$identity_dir/identity.pub" ]; then
      exit 0
    fi
    if [ -e "$identity_dir/identity" ] || [ -e "$identity_dir/identity.pub" ]; then
      echo "nested managed SSH identity is incomplete" >&2
      exit 1
    fi
    install -d -m 0700 "$identity_dir"
    ssh-keygen -q -t ed25519 -N "" -C vm-managed -f "$identity_dir/identity"
    chmod 0600 "$identity_dir/identity"
    chmod 0644 "$identity_dir/identity.pub"
  ' -- "$NESTED_STATE"
}

install_nested_vm() {
  local machine=$1
  tar -C "$REPOSITORY_DIR" -cf - \
      build/bin/vm integration/tests/network-pairing-multihost \
    | outer_vm shell "$machine" -- tar -C /home/vm -xf -
  outer_vm shell "$machine" -- \
    sudo /home/vm/build/bin/vm host setup --apply --skip-deps --user-id 1000
  outer_vm shell "$machine" -- /usr/local/bin/vm setup
  outer_vm shell "$machine" -- /usr/local/bin/vm doctor
  ensure_nested_identity "$machine"
}

stack_up() {
  local machine=$1 stack_file=$2 key
  key=$(outer_vm shell "$machine" -- cat "$NESTED_STATE/ssh/identity.pub")
  outer_vm shell "$machine" -- \
    env VM_INTEGRATION_SSH_AUTHORIZED_KEY="$key" \
    /usr/local/bin/vm --state-dir "$NESTED_STATE" \
    stack up -f "/home/vm/integration/tests/network-pairing-multihost/$stack_file"
}

if [[ "${VM_INTEGRATION_PACKER_LOG:-}" == 1 ]]; then
  export PACKER_LOG=1
fi

install -d -m 0700 "$VM_INTEGRATION_STATE_DIR"
outer_vm stack validate -f "$TEST_DIR/vm.yaml"
outer_vm stack up -f "$TEST_DIR/vm.yaml"

configure_address site-a 02:00:00:93:00:10 10.93.0.10/24
configure_address site-b 02:00:00:93:00:20 10.93.0.20/24
configure_address site-c 02:00:00:93:00:30 10.93.0.30/24

for machine in site-a site-b site-c; do
  install_nested_vm "$machine"
done

for pair in "site-a site-b" "site-a site-c" "site-b site-c"; do
  read -r first second <<<"$pair"
  first_key=$(outer_vm shell "$first" -- cat "$NESTED_STATE/ssh/identity.pub")
  second_key=$(outer_vm shell "$second" -- cat "$NESTED_STATE/ssh/identity.pub")
  if [[ "$first_key" == "$second_key" ]]; then
    printf '%s and %s unexpectedly share a nested SSH identity\n' \
      "$first" "$second" >&2
    exit 1
  fi
done

nested_vm site-a stack validate \
  -f /home/vm/integration/tests/network-pairing-multihost/site-a.yaml
nested_vm site-b stack validate \
  -f /home/vm/integration/tests/network-pairing-multihost/site-b.yaml
nested_vm site-c stack validate \
  -f /home/vm/integration/tests/network-pairing-multihost/site-c.yaml

nested_vm site-a build -t "$IMAGE_TAG" \
  /home/vm/integration/tests/network-pairing-multihost/images/node
source_hash=$(nested_vm site-a image list --quiet)
if [[ ! "$source_hash" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  printf 'site A returned an invalid image hash: %s\n' "$source_hash" >&2
  exit 1
fi

for machine in site-b site-c; do
  imported_hash=$(nested_vm site-a image export "$IMAGE_TAG" --output - \
    | nested_vm "$machine" image import --tag "$IMAGE_TAG" -)
  if [[ "$imported_hash" != "$source_hash" ]]; then
    printf '%s imported %s, expected %s\n' \
      "$machine" "$imported_hash" "$source_hash" >&2
    exit 1
  fi
done

stack_up site-a site-a.yaml
stack_up site-b site-b.yaml
stack_up site-c site-c.yaml

printf 'network-pairing-multihost: three independent L1 sites are ready.\n'

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

: "${VM_INTEGRATION_STATE_DIR:?VM_INTEGRATION_STATE_DIR is required}"
: "${VM_INTEGRATION_VM_BINARY:?VM_INTEGRATION_VM_BINARY is required}"
: "${VM_INTEGRATION_RELEASE_DIR:?VM_INTEGRATION_RELEASE_DIR is required}"
readonly TEST_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$TEST_DIR/../../.." && pwd)"
readonly VM_BINARY="$VM_INTEGRATION_VM_BINARY"
readonly SOURCE_REVISION="${VM_INTEGRATION_SOURCE_REVISION:-unknown}"
readonly GUEST_RELEASE_DIR="/home/vm/release-candidate"
readonly GUEST_TEST_DIR="/home/vm/integration/tests/release-install"
readonly BUILD_STATE="/home/vm/integration/.state/release-install/build"
readonly RUNTIME_STATE="/home/vm/integration/.state/release-install/runtime"
readonly IMAGE_TAG="integration/release-install/workload"
readonly IMAGE_ARTIFACT="/home/vm/integration/.state/release-install/workload.vmi"
release_revision=$SOURCE_REVISION
if [[ ! "$release_revision" =~ ^[0-9a-f]{7,64}$ ]]; then
  release_revision="1111111111111111111111111111111111111111"
fi
readonly RELEASE_REVISION="$release_revision"

outer_vm() {
  "$VM_BINARY" --state-dir "$VM_INTEGRATION_STATE_DIR" "$@"
}

candidate_vm() {
  local state_dir=$1
  shift
  outer_vm shell candidate -- /usr/local/bin/vm --state-dir "$state_dir" "$@"
}

ensure_runtime_identity() {
  outer_vm shell candidate -- sh -ceu '
    identity_dir="$1/ssh"
    if [ -f "$identity_dir/identity" ] && [ -f "$identity_dir/identity.pub" ]; then
      exit 0
    fi
    if [ -e "$identity_dir/identity" ] || [ -e "$identity_dir/identity.pub" ]; then
      echo "release-install managed SSH identity is incomplete" >&2
      exit 1
    fi
    install -d -m 0700 "$identity_dir"
    ssh-keygen -q -t ed25519 -N "" -C vm-managed -f "$identity_dir/identity"
    chmod 0600 "$identity_dir/identity"
    chmod 0644 "$identity_dir/identity.pub"
  ' -- "$RUNTIME_STATE"
}

test -d "$VM_INTEGRATION_RELEASE_DIR"
install -d -m 0700 "$VM_INTEGRATION_STATE_DIR"
outer_vm stack validate -f "$TEST_DIR/vm.yaml"
outer_vm stack up -f "$TEST_DIR/vm.yaml"

outer_vm shell candidate -- install -d -m 0700 "$GUEST_RELEASE_DIR"
tar -C "$VM_INTEGRATION_RELEASE_DIR" -cf - . \
  | outer_vm shell candidate -- tar -C "$GUEST_RELEASE_DIR" -xf -
tar -C "$REPOSITORY_DIR" -cf - integration/tests/release-install \
  | outer_vm shell candidate -- tar -C /home/vm -xf -

outer_vm shell candidate -- sh -ceu '
  release_dir=$1
  revision=$2
  cd "$release_dir"
  sha256sum --check SHA256SUMS
  set -- vm-*-linux-amd64.tar.gz
  test "$#" -eq 1
  archive=$1
  test -f "$archive"
  version=${archive#vm-}
  version=${version%-linux-amd64.tar.gz}
  install -d -m 0700 extracted
  tar -xzf "$archive" -C extracted
  candidate="$release_dir/extracted/vm-${version}-linux-amd64/vm"
  test -x "$candidate"
  version_json=$($candidate version --format json)
  case "$version_json" in
    *"\"version\":\"$version\""*"\"revision\":\"$revision\""*"\"dirty\":false"*) ;;
    *)
      printf "release candidate has unexpected provenance: %s\n" "$version_json" >&2
      exit 1
      ;;
  esac
  . /etc/os-release
  case "$ID" in
    debian|ubuntu)
      sudo env DEBIAN_FRONTEND=noninteractive apt-get purge -y packer
      sudo rm -f \
        /etc/apt/keyrings/hashicorp.asc \
        /etc/apt/sources.list.d/hashicorp.list \
        /etc/apt/sources.list.d/hashicorp.sources \
        /usr/share/keyrings/hashicorp-archive-keyring.gpg
      if command -v packer >/dev/null 2>&1; then
        echo "release-install failed to remove the pre-provisioned Packer package" >&2
        exit 1
      fi
      sudo "$candidate" host setup --apply \
        --user-id "$(id -u)"
      command -v packer >/dev/null
      test -s /etc/apt/keyrings/hashicorp.asc
      test "$(stat -c %a /etc/apt/keyrings/hashicorp.asc)" = 644
      grep -Fq -- "-----BEGIN PGP PUBLIC KEY BLOCK-----" \
        /etc/apt/keyrings/hashicorp.asc
      grep -Fq "URIs: https://apt.releases.hashicorp.com" \
        /etc/apt/sources.list.d/hashicorp.sources
      grep -Fq "Signed-By: /etc/apt/keyrings/hashicorp.asc" \
        /etc/apt/sources.list.d/hashicorp.sources
      test ! -e /etc/apt/sources.list.d/hashicorp.list
      ;;
    *)
      sudo "$candidate" host setup --apply --skip-deps --user-id "$(id -u)"
      ;;
  esac
  cmp "$candidate" /usr/local/bin/vm
  /usr/local/bin/vm setup
  systemctl --user is-active --quiet vm-daemon.service
  systemctl --user show --property=ExecStart --value vm-daemon.service \
    | grep -Fq /usr/local/bin/vm
  /usr/local/bin/vm doctor
' -- "$GUEST_RELEASE_DIR" "$RELEASE_REVISION"

if [[ "${VM_INTEGRATION_PACKER_LOG:-}" == 1 ]]; then
  packer_log=1
else
  packer_log=""
fi
outer_vm shell candidate -- \
  env PACKER_LOG="$packer_log" /usr/local/bin/vm --state-dir "$BUILD_STATE" \
    build -t "$IMAGE_TAG" "$GUEST_TEST_DIR/images/workload"
source_hash=$(candidate_vm "$BUILD_STATE" image list --quiet)
if [[ ! "$source_hash" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  printf 'release-install source image hash is invalid: %s\n' "$source_hash" >&2
  exit 1
fi

candidate_vm "$BUILD_STATE" image export "$IMAGE_TAG" --output "$IMAGE_ARTIFACT"
ensure_runtime_identity
imported_hash=$(candidate_vm "$RUNTIME_STATE" image import \
  --tag "$IMAGE_TAG" "$IMAGE_ARTIFACT")
if [[ "$imported_hash" != "$source_hash" ]]; then
  printf 'release-install imported %s, expected %s\n' \
    "$imported_hash" "$source_hash" >&2
  exit 1
fi

runtime_key=$(outer_vm shell candidate -- cat "$RUNTIME_STATE/ssh/identity.pub")
outer_vm shell candidate -- env VM_INTEGRATION_SSH_AUTHORIZED_KEY="$runtime_key" \
  /usr/local/bin/vm --state-dir "$RUNTIME_STATE" \
    stack validate -f "$GUEST_TEST_DIR/workload.yaml"
outer_vm shell candidate -- env VM_INTEGRATION_SSH_AUTHORIZED_KEY="$runtime_key" \
  /usr/local/bin/vm --state-dir "$RUNTIME_STATE" \
    stack up -f "$GUEST_TEST_DIR/workload.yaml"

printf 'release-install: installed the release archive and booted its imported workload.\n'

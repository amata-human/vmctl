#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail

readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
readonly SOURCE_DIR="$REPOSITORY_DIR/internal/clients/qemu/native"
readonly PASST_SOURCE_DIR="$REPOSITORY_DIR/internal/clients/passt"

usage() {
  printf 'Usage: %s BASE OUTPUT_DIRECTORY [both|passt-only] [CONFIG_FILE]\n' "${0##*/}" >&2
  printf 'BASE must be debian-13, ubuntu-22.04, ubuntu-24.04, ubuntu-26.04, or rocky-10.2.\n' >&2
}
if [[ ( $# -lt 2 || $# -gt 4 ) || -z "$1" || -z "$2" ]]; then usage; exit 2; fi

base=$1
build_mode=${3:-both}
case "$build_mode" in
  both) build_qemu=1 ;;
  passt-only) build_qemu=0 ;;
  *) usage; exit 2 ;;
esac
case "$base" in
  debian-13) docker_base=debian:13 ;;
  ubuntu-22.04|ubuntu-24.04|ubuntu-26.04) docker_base="ubuntu:${base#ubuntu-}" ;;
  rocky-10.2) docker_base=rockylinux/rockylinux:10.2 ;;
  *) usage; exit 2 ;;
esac
command -v docker >/dev/null || { printf 'docker is required to build native tools in a container.\n' >&2; exit 1; }
vm_binary=${VM_INTEGRATION_VM_BINARY:-vm}
if [[ "$vm_binary" != */* ]]; then
  vm_binary=$(command -v -- "$vm_binary") || {
    printf 'vm is required to build native tools through host setup.\n  command: %s\n' "${VM_INTEGRATION_VM_BINARY:-vm}" >&2
    exit 1
  }
fi
[[ -x "$vm_binary" ]] || { printf 'vm executable is missing or not executable.\n  expected path: %s\n' "$vm_binary" >&2; exit 1; }
command -v go >/dev/null || { printf 'go is required to calculate the native QEMU BuildID.\n' >&2; exit 1; }
command -v python3 >/dev/null || { printf 'python3 is required to calculate the native QEMU BuildID.\n' >&2; exit 1; }
BUILD_ID="$(python3 - "$REPOSITORY_DIR" <<'PY'
import hashlib
import pathlib
import subprocess
import sys
root = pathlib.Path(sys.argv[1])
arch = subprocess.check_output(["go", "env", "GOARCH"], text=True).strip()
parts = [arch.encode()]
for name in ("prepare.sh", "build.sh", "vmctl-pci.c"):
    parts.append((root / "internal/clients/qemu/native" / name).read_bytes())
print(hashlib.sha256(b"\0".join(parts)).hexdigest())
PY
)"
readonly PASST_VERSION="$(python3 - "$PASST_SOURCE_DIR/install.go" <<'PY'
import pathlib
import re
import sys
source = pathlib.Path(sys.argv[1]).read_text()
match = re.search(r'^const Version = "([^\"]+)"$', source, re.MULTILINE)
if not match:
    raise SystemExit("could not read the pinned passt version")
print(match.group(1))
PY
)"

mkdir -p -- "$(dirname -- "$2")"
output_parent=$(cd -- "$(dirname -- "$2")" && pwd)
output_directory="$output_parent/$(basename -- "$2")"
if [[ -e "$output_directory" || -L "$output_directory" ]]; then
  printf 'Output directory already exists.\n  output directory: %s\n' "$output_directory" >&2
  exit 1
fi
image="vm-native-qemu-build:${base//./-}-$$"
container=
build_context=$(mktemp -d "${TMPDIR:-/tmp}/vm-native-qemu-build.XXXXXXXX")
cleanup() {
  local status=$?
  trap - EXIT
  if [[ -n "$container" ]]; then docker rm --force "$container" >/dev/null || status=1; fi
  if docker image inspect "$image" >/dev/null 2>&1; then
    docker image rm "$image" >/dev/null || status=1
  fi
  rm -rf -- "$build_context" || status=1
  exit "$status"
}
trap cleanup EXIT

cp -- "$SOURCE_DIR/Containerfile" "$build_context/"
cp -- "$vm_binary" "$build_context/vm"
docker build --network=host --build-arg "BASE_IMAGE=$docker_base" --build-arg "BUILD_ID=$BUILD_ID" \
  --build-arg "BUILD_QEMU=$build_qemu" \
  --build-arg "PASST_VERSION=$PASST_VERSION" \
  --file "$build_context/Containerfile" --tag "$image" "$build_context"
container=$(docker create --network=host "$image" sleep infinity)
docker start "$container" >/dev/null
dependency_args=(--install --accept-all)
if [[ "$build_qemu" == 1 ]]; then dependency_args+=(--native-devices); fi
config_args=()
if [[ -n "${4:-}" ]]; then
  docker exec "$container" mkdir -p /vm-project
  docker cp "$4" "$container:/vm-project/.vm.cfg"
  config_args+=(--workdir /vm-project)
fi
docker exec "${config_args[@]}" "$container" /usr/local/bin/vm host deps "${dependency_args[@]}"
install -d -m 0755 "$output_directory"
if [[ "$build_qemu" == 1 ]]; then
  BUILD_ID=$(docker exec "$container" readlink /usr/local/lib/vm/qemu/current)
  docker cp "$container:/usr/local/lib/vm/qemu/$BUILD_ID" "$output_directory/$BUILD_ID"
  test -x "$output_directory/$BUILD_ID/bin/qemu-system-x86_64"
  test -x "$output_directory/$BUILD_ID/bin/qemu-system-aarch64"
fi
install -d -m 0755 "$output_directory/passt"
docker cp "$container:/usr/local/lib/vm/passt/$PASST_VERSION" \
  "$output_directory/passt/$PASST_VERSION"
test -x "$output_directory/passt/$PASST_VERSION/passt"
if [[ "$build_qemu" == 1 ]]; then
  printf 'Native QEMU and passt built in Docker and copied out.\n  base: %s\n  QEMU artifact: %s/%s\n  passt artifact: %s/passt/%s/passt\n' \
    "$docker_base" "$output_directory" "$BUILD_ID" "$output_directory" "$PASST_VERSION"
else
  printf 'Passt built in Docker and copied out.\n  base: %s\n  artifact: %s/passt/%s/passt\n' \
    "$docker_base" "$output_directory" "$PASST_VERSION"
fi

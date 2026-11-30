#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail

readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

usage() {
  printf 'Usage: %s BASE OUTPUT_DIRECTORY\n\n' "${0##*/}" >&2
  printf 'BASE must be debian-13, ubuntu-22.04, ubuntu-24.04, ubuntu-26.04, or rocky-10.2. The matching integration L1 image and Docker-built QEMU and passt artifacts must exist.\n' >&2
}

if [[ $# != 2 || -z "$1" || -z "$2" ]]; then
  usage
  exit 2
fi

base=$1
case "$base" in
  debian-13|ubuntu-22.04|ubuntu-24.04|ubuntu-26.04|rocky-10.2) ;;
  *) usage; exit 2 ;;
esac
readonly BASE="$base"
VM_BINARY=${VM_INTEGRATION_VM_BINARY:-vm}
if [[ "$VM_BINARY" != */* ]]; then
  resolved_vm_binary=$(command -v -- "$VM_BINARY") || {
    printf 'Vmctl executable is unavailable on PATH.\n  command: %s\n' "$VM_BINARY" >&2
    exit 1
  }
  VM_BINARY=$resolved_vm_binary
fi
readonly VM_BINARY
GUEST_VM_BINARY=${VM_INTEGRATION_GUEST_VM_BINARY:-$VM_BINARY}
if [[ "$GUEST_VM_BINARY" != */* ]]; then
  resolved_guest_vm_binary=$(command -v -- "$GUEST_VM_BINARY") || {
    printf 'Guest vm executable is unavailable on PATH.\n  command: %s\n' "$GUEST_VM_BINARY" >&2
    exit 1
  }
  GUEST_VM_BINARY=$resolved_guest_vm_binary
fi
readonly GUEST_VM_BINARY
readonly BUILD_ROOT="${VM_INTEGRATION_NATIVE_QEMU_BUILD_ROOT:-$INTEGRATION_DIR/.work/native-qemu}"
readonly DIAGNOSTICS_DIRECTORY="$BUILD_ROOT/diagnostics"
readonly STATE_DIR="${VM_INTEGRATION_STATE_DIR:-$INTEGRATION_DIR/.work/build/state}"
readonly IMAGE="integration/l1-$BASE"
command -v python3 >/dev/null || { printf 'python3 is required.\n' >&2; exit 1; }
command -v go >/dev/null || { printf 'go is required to calculate the native QEMU BuildID.\n' >&2; exit 1; }
readonly BUILD_ID="$(python3 - "$REPOSITORY_DIR" <<'PY'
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
readonly PASST_VERSION="$(python3 - "$REPOSITORY_DIR/internal/clients/passt/install.go" <<'PY'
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

if [[ ! -x "$VM_BINARY" ]]; then
  printf 'Vmctl executable is missing or not executable.\n  expected path: %s\n' "$VM_BINARY" >&2
  exit 1
fi
if [[ ! -x "$GUEST_VM_BINARY" ]]; then
  printf 'Guest vm executable is missing or not executable.\n  expected path: %s\n' "$GUEST_VM_BINARY" >&2
  exit 1
fi
install -d -m 0755 -- "$(dirname -- "$2")"
output_parent=$(cd -- "$(dirname -- "$2")" && pwd)
output_directory="$output_parent/$(basename -- "$2")"
install -d -m 0755 "$output_parent"
artifact_available=0
if [[ -e "$output_directory" || -L "$output_directory" ]]; then
  if [[ -d "$output_directory" && ! -L "$output_directory" \
      && -x "$output_directory/$BUILD_ID/bin/qemu-system-x86_64" \
      && -x "$output_directory/$BUILD_ID/bin/qemu-system-aarch64" \
      && -x "$output_directory/passt/$PASST_VERSION/passt" ]]; then
    artifact_available=1
  else
    printf 'Output directory exists but does not contain the expected native QEMU and passt artifacts.\n  output directory: %s\n' "$output_directory" >&2
    exit 1
  fi
fi
work_directory=$(mktemp -d "$output_parent/.native-qemu-test.XXXXXXXX")
stack_file="$work_directory/stack.yaml"
test_running=0
runtime_directory=

capture_diagnostic() {
  local label=$1
  shift
  local status=0
  if timeout --foreground 30s "$@" >"$DIAGNOSTICS_DIRECTORY/$label.log" 2>&1; then
    return 0
  else
    status=$?
  fi
  printf 'Diagnostic command exited with status %d.\n' "$status" \
    >>"$DIAGNOSTICS_DIRECTORY/$label.log"
}

capture_failure_diagnostics() {
  if ! install -d -m 0700 "$DIAGNOSTICS_DIRECTORY"; then
    printf 'warning: unable to create native QEMU diagnostics directory: %s\n' \
      "$DIAGNOSTICS_DIRECTORY" >&2
    return
  fi
  printf 'Collecting native QEMU TCG guest diagnostics in %s\n' \
    "$DIAGNOSTICS_DIRECTORY" >&2
  capture_diagnostic machine-inspect \
    "$VM_BINARY" --state-dir "$STATE_DIR" inspect l1
  capture_diagnostic serial-console \
    "$VM_BINARY" --state-dir "$STATE_DIR" logs l1
  capture_diagnostic guest-boot-journal \
    "$VM_BINARY" --state-dir "$STATE_DIR" shell l1 -- \
      sudo journalctl --no-pager -b -n 300
  if [[ -f "$BUILD_ROOT/vm-daemon.log" ]]; then
    cp -- "$BUILD_ROOT/vm-daemon.log" "$DIAGNOSTICS_DIRECTORY/vm-daemon.log" \
      || printf 'warning: unable to copy the VM daemon log.\n' >&2
  fi
}

cleanup_stack() {
  local manifest=$1
  if "$VM_BINARY" --state-dir "$STATE_DIR" stack down -f "$manifest" >/dev/null; then
    return 0
  fi
  "$VM_BINARY" --state-dir "$STATE_DIR" kill l1 >/dev/null || return 1
  "$VM_BINARY" --state-dir "$STATE_DIR" stack rm native-qemu-build-test >/dev/null
}

cleanup() {
  local status=$?
  trap - EXIT
  if (( test_running )) && (( status != 0 )); then
    capture_failure_diagnostics
  fi
  if (( test_running )); then
    cleanup_stack "$stack_file" || status=1
  fi
  if [[ -n "$runtime_directory" ]]; then
    stop_vm_daemon || status=1
    remove_vm_runtime_directory "$runtime_directory" || status=1
  fi
  rm -rf -- "$work_directory" || status=1
  exit "$status"
}
trap cleanup EXIT

wait_for_guest() {
  local deadline=$((SECONDS + 180))
  until "$VM_BINARY" --state-dir "$STATE_DIR" shell l1 -- true >/dev/null 2>&1; do
    if (( SECONDS >= deadline )); then
      printf 'The %s guest did not accept vm shell commands before the startup deadline.\n' "$IMAGE" >&2
      return 1
    fi
    sleep 2
  done
}

wait_for_package_manager() {
  printf 'Waiting for first-boot package manager activity to finish.\n'
  if ! "$VM_BINARY" --state-dir "$STATE_DIR" shell l1 -- sh -ceu '
    deadline=$(( $(date +%s) + 300 ))
    while systemctl is-active --quiet apt-daily.service apt-daily-upgrade.service dnf-makecache.service packagekit.service; do
      if [ "$(date +%s)" -ge "$deadline" ]; then
        echo "Timed out waiting for the first-boot package manager activity to finish." >&2
        exit 1
      fi
      sleep 2
    done
  '; then
    printf 'The %s guest package manager did not become idle.\n' "$IMAGE" >&2
    return 1
  fi
}

install -d -m 0700 "$STATE_DIR"
ensure_vm_identity "$STATE_DIR"
export VM_INTEGRATION_SSH_AUTHORIZED_KEY
VM_INTEGRATION_SSH_AUTHORIZED_KEY=$(tr -d '\n' <"$STATE_DIR/ssh/identity.pub")
prepare_l1_runtime "$BUILD_ROOT/config"
runtime_directory=$L1_RUNTIME_DIR
start_vm_daemon "$VM_BINARY" "$BUILD_ROOT/vm-daemon.log"
if [[ "${VM_INTEGRATION_PULL_REMOTE:-}" == 1 ]]; then
  remote_reference=$(remote_l1_reference "$BASE")
  printf 'Pulling %s\n' "$remote_reference"
  "$VM_BINARY" --state-dir "$STATE_DIR" image pull --tag "$IMAGE" "$remote_reference"
fi
cat >"$stack_file" <<EOF
version: "0.1"
name: native-qemu-build-test
vms:
  l1:
    image: $IMAGE
    cpus: 4
    memory_mib: 8192
    allow_egress: true
    env:
      VM_INTEGRATION_SSH_AUTHORIZED_KEY:
        valueFrom:
          env: VM_INTEGRATION_SSH_AUTHORIZED_KEY
    accelerator: tcg
EOF
if (( artifact_available )); then
  printf 'Using the Docker-built QEMU and passt artifacts.\n  QEMU: %s/%s\n  passt: %s/passt/%s/passt\n' \
    "$output_directory" "$BUILD_ID" "$output_directory" "$PASST_VERSION"
else
  printf 'The Docker-built QEMU and passt artifacts are missing. Build them on the host with:\n  %s %s %s\n' \
    "$REPOSITORY_DIR/scripts/build-native-qemu-container.sh" "$BASE" "$output_directory" >&2
  exit 1
fi
printf 'Starting a fresh %s TCG test guest.\n' "$IMAGE"
test_running=1
"$VM_BINARY" --state-dir "$STATE_DIR" stack up -f "$stack_file"
wait_for_guest

tar -C "$(dirname -- "$GUEST_VM_BINARY")" -cf - "$(basename -- "$GUEST_VM_BINARY")" \
| "$VM_BINARY" --state-dir "$STATE_DIR" shell l1 -- \
    sudo sh -ceu 'tar -C /tmp -xf -; install -m 0755 "/tmp/'"$(basename -- "$GUEST_VM_BINARY")"'" /usr/local/bin/vm'

tar -C "$output_directory" -cf - "$BUILD_ID" \
| "$VM_BINARY" --state-dir "$STATE_DIR" shell l1 -- \
    sudo sh -ceu 'install -d -m 0755 /usr/local/lib/vm/qemu; tar -C /usr/local/lib/vm/qemu -xf -'

tar -C "$output_directory" -cf - passt \
| "$VM_BINARY" --state-dir "$STATE_DIR" shell l1 -- \
    sudo sh -ceu 'install -d -m 0755 /usr/local/lib/vm; tar -C /usr/local/lib/vm -xf -'

wait_for_package_manager

"$VM_BINARY" --state-dir "$STATE_DIR" shell l1 -- \
  sudo /usr/local/bin/vm host setup --apply --native-devices --user-id 1000 --accept-all
"$VM_BINARY" --state-dir "$STATE_DIR" shell l1 -- /usr/local/bin/vm doctor

printf 'Native QEMU TCG doctor test passed.\n  artifact: %s/%s\n' "$output_directory" "$BUILD_ID"

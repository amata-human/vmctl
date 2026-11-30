#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail
umask 077

TEST_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
readonly TEST_DIR
# Reuse the acceptance harness's private runtime directory and process cleanup.
# shellcheck source=../../scripts/lib.sh
. "$TEST_DIR/../../scripts/lib.sh"

for required in vm vm-integration-registry python3 curl; do
  if ! command -v "$required" >/dev/null; then
    printf 'stack-publishing requires %s in PATH\n' "$required" >&2
    exit 1
  fi
done
if [[ $(uname -s) != Linux || ! -r /dev/kvm || ! -w /dev/kvm ]]; then
  printf 'stack-publishing requires a Linux test host with readable and writable /dev/kvm\n' >&2
  exit 1
fi
case $(uname -m) in
  x86_64) guest_arch=x86_64; library_arch=amd64 ;;
  aarch64 | arm64) guest_arch=aarch64; library_arch=arm64 ;;
  *) printf 'stack-publishing: unsupported host architecture\n' >&2; exit 1 ;;
esac
parent=${VM_STACK_PUBLISHING_PARENT:-library/ubuntu-26.04-$library_arch:latest}
run_dir=$(mktemp -d "${TMPDIR:-/tmp}/vm-stack-publishing.XXXXXXXX")
producer="$run_dir/producer"
consumer="$run_dir/consumer"
registry_pid=""
runtime_dir=""
daemon_started=0
readonly run_dir producer consumer

cleanup() {
  local status=$? cleanup_failed=0 state manifest
  trap - EXIT INT TERM
  if [[ "$daemon_started" == 1 ]]; then
    for state in "$consumer" "$producer"; do
      manifest="$state/vm.yaml"
      if [[ -f "$state/state/state.db" && -f "$manifest" ]]; then
        if ! vm --state-dir "$state/state" stack down --force --remove-orphans -f "$manifest"; then
          printf 'stack-publishing: failed to remove VMs in %s\n' "$state/state" >&2
          cleanup_failed=1
        fi
      fi
    done
    if ! stop_vm_daemon; then
      printf 'stack-publishing: failed to stop the test daemon\n' >&2
      cleanup_failed=1
    fi
  fi
  if [[ -n "$registry_pid" ]]; then
    if ! stop_library_test_process "$registry_pid" 'stack publishing registry'; then
      printf 'stack-publishing: failed to stop the registry\n' >&2
      cleanup_failed=1
    fi
  fi
  if [[ "$cleanup_failed" == 0 ]]; then
    if [[ -n "$runtime_dir" ]] && ! remove_vm_runtime_directory "$runtime_dir"; then
      cleanup_failed=1
    fi
    if [[ "$status" == 0 ]]; then
      if ! rm -rf -- "$run_dir"; then
        printf 'stack-publishing: failed to remove test files: %s\n' "$run_dir" >&2
        cleanup_failed=1
      fi
    else
      printf 'stack-publishing: failure logs retained in %s; test VMs were removed\n' "$run_dir" >&2
    fi
  else
    printf 'stack-publishing: cleanup incomplete; inspect %s before removing its state\n' "$run_dir" >&2
  fi
  if [[ "$cleanup_failed" != 0 ]]; then status=1; fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

install -d -m 0700 "$producer/images/node" "$consumer" "$run_dir/config" "$run_dir/registry"
cp -R "$TEST_DIR/build/." "$producer/images/node/"
python3 "$TEST_DIR/check.py" recipe "$producer/images/node/Image.pkr.hcl" "$guest_arch"
if [[ "$guest_arch" == aarch64 ]]; then
  install -d -m 0700 "$producer/images/node/firmware"
  install -m 0600 /usr/share/AAVMF/AAVMF_CODE.fd /usr/share/AAVMF/AAVMF_VARS.fd "$producer/images/node/firmware/"
  # Firmware is a runtime asset, retained alongside the unchanged consumer
  # manifest even though the consumer has no image build directory.
  for directory in "$producer" "$consumer"; do
    install -d -m 0700 "$directory/firmware"
    install -m 0600 /usr/share/qemu-efi-aarch64/QEMU_EFI.fd "$directory/firmware/QEMU_EFI.fd"
  done
fi

# Export only through the caller's matching daemon, before isolating this run.
parent_artifact=${VM_STACK_PUBLISHING_PARENT_ARTIFACT:-}
if [[ -z "$parent_artifact" ]]; then
  parent_artifact="$run_dir/parent.vmi"
  source_options=()
  if [[ -n "${VM_STACK_PUBLISHING_SOURCE_STATE_DIR:-}" ]]; then
    source_options=(--state-dir "$VM_STACK_PUBLISHING_SOURCE_STATE_DIR")
  fi
  vm "${source_options[@]}" image export --output "$parent_artifact" "$parent"
fi

runtime_dir=$(create_vm_runtime_directory)
export XDG_RUNTIME_DIR="$runtime_dir"
export XDG_CONFIG_HOME="$run_dir/config"
daemon_started=1
start_vm_daemon vm "$run_dir/daemon.log" command-only
vm --state-dir "$producer/state" image import --tag stack-publishing/parent "$parent_artifact"

registry_port=$(python3 - <<'PY'
import socket
with socket.socket() as listener:
    listener.bind(("127.0.0.1", 0))
    print(listener.getsockname()[1])
PY
)
registry_host="127.0.0.1:$registry_port"
reference="$registry_host/vm/stack-publishing:acceptance"
registry_user=stack-publishing
registry_password=local-acceptance-only
vm-integration-registry --listen "$registry_host" --storage "$run_dir/registry" \
  --username "$registry_user" --password "$registry_password" >"$run_dir/registry.log" 2>&1 &
registry_pid=$!
registry_ready=0
for ((attempt = 0; attempt < 100; attempt++)); do
  if ! kill -0 "$registry_pid" 2>/dev/null; then
    printf 'stack-publishing: registry exited before becoming ready\n' >&2
    exit 1
  fi
  if curl -fsS --user "$registry_user:$registry_password" "http://$registry_host/v2/" >/dev/null 2>&1; then
    registry_ready=1
    break
  fi
  sleep 0.1
done
if [[ "$registry_ready" != 1 ]]; then
  printf 'stack-publishing: registry did not become ready\n' >&2
  exit 1
fi
printf '%s\n' "$registry_password" | vm --state-dir "$producer/state" image login "$registry_host" \
  --username "$registry_user" --password-stdin

python3 "$TEST_DIR/check.py" render "$producer/vm.yaml" "$reference" "$guest_arch"
vm --state-dir "$producer/state" stack build -f "$producer/vm.yaml"
expected_hash=$(vm --state-dir "$producer/state" image layers "$reference" | tail -n 1)
if [[ ! "$expected_hash" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  printf 'stack-publishing: invalid producer image hash: %s\n' "$expected_hash" >&2
  exit 1
fi
vm --state-dir "$producer/state" stack push -f "$producer/vm.yaml"
cp "$producer/vm.yaml" "$consumer/vm.yaml"
cmp "$producer/vm.yaml" "$consumer/vm.yaml"
test ! -e "$consumer/images"

# Build the replacement before installing the consumer's failing Packer sentinel.
# Only the tracked recipe changes; the published tag still selects the first
# image when the source-free consumer starts.
python3 "$TEST_DIR/check.py" replacement-recipe "$producer/images/node/Image.pkr.hcl"
vm --state-dir "$producer/state" stack build -f "$producer/vm.yaml"
replacement_hash=$(vm --state-dir "$producer/state" image layers "$reference" | tail -n 1)
if [[ ! "$replacement_hash" =~ ^sha256:[0-9a-f]{64}$ || "$replacement_hash" == "$expected_hash" ]]; then
  printf 'stack-publishing: changed build input did not produce a distinct image hash\n' >&2
  exit 1
fi

# A consumer must not invoke Packer. Restart the owned daemon with a failing
# sentinel first in PATH, without changing the installed builder.
stop_vm_daemon
install -d -m 0700 "$run_dir/consumer-tools"
cat >"$run_dir/consumer-tools/packer" <<'SH'
#!/bin/sh
printf '%s\n' 'consumer unexpectedly invoked the image builder' >&2
printf '%s\n' invoked >"${VM_STACK_PUBLISHING_BUILD_SENTINEL:?}"
exit 99
SH
chmod 0700 "$run_dir/consumer-tools/packer"
export VM_STACK_PUBLISHING_BUILD_SENTINEL="$run_dir/consumer-invoked-packer"
export PATH="$run_dir/consumer-tools:$PATH"
start_vm_daemon vm "$run_dir/consumer-daemon.log" command-only
vm --state-dir "$consumer/state" stack validate -f "$consumer/vm.yaml"
vm --state-dir "$consumer/state" stack config -f "$consumer/vm.yaml" >"$run_dir/consumer-config.yaml"

if vm --state-dir "$consumer/state" stack up -f "$consumer/vm.yaml" --pull never >"$run_dir/missing.out" 2>"$run_dir/missing.err"; then
  printf 'stack-publishing: --pull never unexpectedly deployed a missing image\n' >&2
  exit 1
fi
vm --state-dir "$consumer/state" ps -a --format json | python3 -c \
  'import json, sys; machines=json.load(sys.stdin)["machines"]; assert not machines, machines'

manifest_path=/v2/vm/stack-publishing/manifests/acceptance
before=$(python3 "$TEST_DIR/check.py" requests "$run_dir/registry.log" "$manifest_path")
vm --state-dir "$consumer/state" stack up -f "$consumer/vm.yaml"
after=$(python3 "$TEST_DIR/check.py" requests "$run_dir/registry.log" "$manifest_path")
if ((after - before != 1)); then
  printf 'stack-publishing: shared image fetched %d times; expected once\n' "$((after - before))" >&2
  exit 1
fi

snapshot() {
  local directory=$1 machine actual_marker
  install -d -m 0700 "$directory"
  for machine in controller worker; do
    vm --state-dir "$consumer/state" inspect "$machine" >"$directory/$machine.json"
    actual_marker=$(vm --state-dir "$consumer/state" shell "$machine" -- cat /etc/vm-stack-publishing)
    if [[ "$actual_marker" != "$expected_marker" ]]; then
      printf 'stack-publishing: %s booted unexpected image contents\n' "$machine" >&2
      exit 1
    fi
  done
  python3 "$TEST_DIR/check.py" machines "$directory" "$expected_hash" "$reference"
}
expected_marker='stack publishing acceptance'
snapshot "$run_dir/initial"

# Moving a registry tag must be explicit and must not replace running guest
# disks. Preserve a guest-written marker in addition to runtime identities.
for machine in controller worker; do
  vm --state-dir "$consumer/state" shell "$machine" -- sh -c \
    'printf "%s\n" "$1" > /var/tmp/vm-stack-publishing-state' sh "$machine-private-state"
done
if vm --state-dir "$producer/state" stack push -f "$producer/vm.yaml" >"$run_dir/push-conflict.out" 2>"$run_dir/push-conflict.err"; then
  printf 'stack-publishing: push replaced an existing registry tag without --replace\n' >&2
  exit 1
fi
python3 "$TEST_DIR/check.py" failure "$run_dir/push-conflict.err" \
  "retry with '--replace' to move the existing remote tag"
vm --state-dir "$producer/state" image inspect --remote "$reference" >"$run_dir/remote-after-conflict.json"
python3 "$TEST_DIR/check.py" remote "$run_dir/remote-after-conflict.json" "$expected_hash"
vm --state-dir "$producer/state" stack push --replace -f "$producer/vm.yaml"
vm --state-dir "$producer/state" image inspect --remote "$reference" >"$run_dir/remote-replaced.json"
python3 "$TEST_DIR/check.py" remote "$run_dir/remote-replaced.json" "$replacement_hash"
if vm --state-dir "$consumer/state" stack pull -f "$consumer/vm.yaml" >"$run_dir/pull-conflict.out" 2>"$run_dir/pull-conflict.err"; then
  printf 'stack-publishing: pull replaced an existing local image without --replace\n' >&2
  exit 1
fi
python3 "$TEST_DIR/check.py" failure "$run_dir/pull-conflict.err" \
  'image name already points to a different artifact'
selected_hash=$(vm --state-dir "$consumer/state" image layers "$reference" | tail -n 1)
if [[ "$selected_hash" != "$expected_hash" ]]; then
  printf 'stack-publishing: rejected pull changed the local image\n' >&2
  exit 1
fi
vm --state-dir "$consumer/state" stack pull --replace -f "$consumer/vm.yaml"
selected_hash=$(vm --state-dir "$consumer/state" image layers "$reference" | tail -n 1)
retained_hash=$(vm --state-dir "$consumer/state" image layers "$expected_hash" | tail -n 1)
if [[ "$selected_hash" != "$replacement_hash" || "$retained_hash" != "$expected_hash" ]]; then
  printf 'stack-publishing: replacing the image lost its original history or selected the wrong hash\n' >&2
  exit 1
fi
vm --state-dir "$consumer/state" image list >"$run_dir/replacement-history.txt"
python3 "$TEST_DIR/check.py" history "$run_dir/replacement-history.txt" "$reference" "$expected_hash" "$replacement_hash"
if vm --state-dir "$consumer/state" stack up -f "$consumer/vm.yaml" >"$run_dir/drift.out" 2>"$run_dir/drift.err"; then
  printf 'stack-publishing: up silently accepted a changed image for running machines\n' >&2
  exit 1
fi
python3 "$TEST_DIR/check.py" failure "$run_dir/drift.err" \
  'stack machine configuration changed' 'changed field: image'
snapshot "$run_dir/replaced"
python3 "$TEST_DIR/check.py" machines "$run_dir/replaced" "$expected_hash" "$reference" --previous "$run_dir/initial"
for machine in controller worker; do
  private_state=$(vm --state-dir "$consumer/state" shell "$machine" -- cat /var/tmp/vm-stack-publishing-state)
  if [[ "$private_state" != "$machine-private-state" ]]; then
    printf 'stack-publishing: replacement changed %s writable guest state\n' "$machine" >&2
    exit 1
  fi
done

# Exercise explicit pull independently of the automatic acquisition path.
vm --state-dir "$consumer/state" stack down --force -f "$consumer/vm.yaml"
vm --state-dir "$consumer/state" system prune --all
remaining_images=$(vm --state-dir "$consumer/state" image list --quiet)
if [[ -n "$remaining_images" ]]; then
  printf 'stack-publishing: consumer images remain after teardown and prune\n' >&2
  exit 1
fi
expected_hash="$replacement_hash"
expected_marker='stack publishing replacement'
vm --state-dir "$consumer/state" stack pull -f "$consumer/vm.yaml" controller worker
pulled_hash=$(vm --state-dir "$consumer/state" image layers "$reference" | tail -n 1)
if [[ "$pulled_hash" != "$expected_hash" ]]; then
  printf 'stack-publishing: explicit pull changed image identity\n  expected: %s\n  actual: %s\n' "$expected_hash" "$pulled_hash" >&2
  exit 1
fi
stop_library_test_process "$registry_pid" 'stack publishing registry'
registry_pid=""
vm --state-dir "$consumer/state" stack up -f "$consumer/vm.yaml" --pull never
snapshot "$run_dir/offline"
vm --state-dir "$consumer/state" stack up -f "$consumer/vm.yaml"
snapshot "$run_dir/repeated"
python3 "$TEST_DIR/check.py" machines "$run_dir/repeated" "$expected_hash" "$reference" --previous "$run_dir/offline"
test ! -e "$VM_STACK_PUBLISHING_BUILD_SENTINEL"
printf 'stack-publishing: build, push, source-free up, replacement, retained guest state, explicit pull, and offline reuse passed for %s\n' "$expected_hash"

#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

if [[ "${VM_INTEGRATION_CONTAINER:-}" != 1 ]]; then
  require_command docker
  run_in_launcher "$REPOSITORY_DIR/integration/scripts/check.sh"
fi

require_file "$REPOSITORY_DIR/build/bin/vm"
require_file "$INTEGRATION_DIR/scripts/run-l0-acceptance.sh"
require_file "$INTEGRATION_DIR/scripts/run-l1-compat.sh"
validate_base_selection
validate_acceptance_selection

if [[ "$(acceptance_require_kvm)" != false \
    || "$(VM_INTEGRATION_REQUIRE_KVM=true acceptance_require_kvm)" != true ]]; then
  printf 'L0 require_kvm boolean parsing is inconsistent.\n' >&2
  exit 1
fi
if VM_INTEGRATION_REQUIRE_KVM=invalid acceptance_require_kvm >/dev/null 2>&1; then
  printf 'L0 require_kvm accepts an invalid value.\n' >&2
  exit 1
fi
if ! acceptance_should_skip_for_kvm true tcg; then
  printf 'L0 KVM-required acceptance does not skip TCG.\n' >&2
  exit 1
fi
if acceptance_should_skip_for_kvm true kvm; then
  printf 'L0 KVM-required acceptance unexpectedly skips KVM.\n' >&2
  exit 1
fi
if acceptance_should_skip_for_kvm false tcg; then
  printf 'L0 ordinary acceptance unexpectedly skips TCG.\n' >&2
  exit 1
fi

readonly L0_WORKFLOW="$REPOSITORY_DIR/.github/workflows/functional-acceptance.yml"
require_file "$L0_WORKFLOW"
annotated_kvm_requirements=$(awk '
  /^[[:space:]]*- test: / { test = $3 }
  /^[[:space:]]*require_kvm: true[[:space:]]*$/ { print test }
' "$L0_WORKFLOW" | sort)
readonly EXPECTED_KVM_REQUIREMENTS=$'devices\nnetwork-pairing\nstack-network-link'
if [[ "$annotated_kvm_requirements" != "$EXPECTED_KVM_REQUIREMENTS" ]]; then
  printf 'L0 workflow KVM requirements do not match the reviewed exception set.\n' >&2
  printf '  expected tests:\n%s\n' "$EXPECTED_KVM_REQUIREMENTS" >&2
  printf '  annotated tests:\n%s\n' "$annotated_kvm_requirements" >&2
  exit 1
fi
for contract in \
    'VM_INTEGRATION_REQUIRE_KVM: ${{ matrix.require_kvm }}' \
    'run: just test-acceptance "${{ matrix.test }}"'; do
  if grep -Fq -- "$contract" "$L0_WORKFLOW"; then
    continue
  fi
  printf 'L0 workflow KVM requirement is missing: %s\n' "$contract" >&2
  exit 1
done
if grep -Fq -- 'continue-on-error:' "$L0_WORKFLOW"; then
  printf 'L0 workflow must not suppress acceptance failures.\n' >&2
  exit 1
fi
for contract in \
    'acceptance_should_skip_for_kvm "$REQUIRE_KVM" "$ACCELERATION"' \
    '::warning title=KVM required::Skipping %s because this runner uses QEMU TCG.'; do
  if grep -Fq -- "$contract" "$INTEGRATION_DIR/scripts/run-l0-acceptance.sh"; then
    continue
  fi
  printf 'L0 runner KVM skip policy is missing: %s\n' "$contract" >&2
  exit 1
done

defined_daemon_tests=$(acceptance_test_definitions)
configured_daemon_tests=$(acceptance_daemon_mode_tests)
if [[ "$configured_daemon_tests" != "$defined_daemon_tests" ]]; then
  printf 'L0 acceptance daemon-mode map does not match direct-host test definitions.\n' >&2
  printf '  configured tests:\n%s\n' "$configured_daemon_tests" >&2
  printf '  defined tests:\n%s\n' "$defined_daemon_tests" >&2
  exit 1
fi
for daemon_case in \
    'command-pxe|full' \
    'power-control|full' \
    'simple-pxe command-pxe|full' \
    'simple-pxe registry-transfer|command-only'; do
  selection=${daemon_case%%|*}
  expected_mode=${daemon_case#*|}
  actual_mode=$(VM_INTEGRATION_TESTS="$selection" acceptance_daemon_mode)
  if [[ "$actual_mode" != "$expected_mode" ]]; then
    printf 'L0 daemon mode for %q is %q; expected %q.\n' \
      "$selection" "$actual_mode" "$expected_mode" >&2
    exit 1
  fi
done

if [[ "$(id -u)" == 0 ]]; then
  printf 'Launcher process unexpectedly runs as root.\n' >&2
  exit 1
fi

"$INTEGRATION_DIR/scripts/check-runtime-directory.sh"
"$INTEGRATION_DIR/scripts/check-l1-result-state.sh"
"$INTEGRATION_DIR/scripts/check-l1-runtime.sh"
"$INTEGRATION_DIR/scripts/check-l1-shell-retry.sh"
"$INTEGRATION_DIR/scripts/check-daemon-process-cleanup.sh"

while IFS= read -r script; do
  bash -n "$script"
done < <(find "$INTEGRATION_DIR" -type f -name '*.sh' -print | sort)

readonly REFERENCE_TEST_REPOSITORY=nvcr.io/example-org/example-team
readonly REFERENCE_TEST_TAG=0123456789abcdef
for image in ubuntu-26.04-amd64 ubuntu-26.04-arm64 vmctl-dev-amd64 vmctl-dev-arm64 \
    bmc-amd64 bmc-arm64 dhcp-amd64 dhcp-arm64 dpu nat-amd64 nat-arm64 \
    nico-deps-amd64 nico-deps-arm64 nico-images-amd64 nico-images-arm64 \
    nico-dpf-amd64 nico-dpf-arm64 nico-pxe-amd64 nico-pxe-arm64 pxe-amd64 pxe-arm64; do
  reference=$(NVCR_REPOSITORY="$REFERENCE_TEST_REPOSITORY" \
    VM_INTEGRATION_LIBRARY_TAG="$REFERENCE_TEST_TAG" \
    remote_library_reference "library/$image")
  expected_reference="$REFERENCE_TEST_REPOSITORY/library-$image:$REFERENCE_TEST_TAG"
  if [[ "$reference" != "$expected_reference" ]]; then
    printf 'Reusable-library tag reference is not a flat NVCR repository.\n' >&2
    printf '  expected reference: %s\n' "$expected_reference" >&2
    printf '  actual reference: %s\n' "$reference" >&2
    exit 1
  fi
done
nested_reference=$(NVCR_REPOSITORY="$REFERENCE_TEST_REPOSITORY" \
  VM_INTEGRATION_LIBRARY_TAG="$REFERENCE_TEST_TAG" \
  remote_library_reference library/network/dhcp)
nested_expected_reference="$REFERENCE_TEST_REPOSITORY/library-network--dhcp:$REFERENCE_TEST_TAG"
if [[ "$nested_reference" != "$nested_expected_reference" ]]; then
  printf 'Nested reusable-library tag reference is ambiguous.\n' >&2
  printf '  expected reference: %s\n' "$nested_expected_reference" >&2
  printf '  actual reference: %s\n' "$nested_reference" >&2
  exit 1
fi
readonly REFERENCE_TEST_DIGEST="sha256:$(printf 'a%.0s' {1..64})"
reference=$(NVCR_REPOSITORY="$REFERENCE_TEST_REPOSITORY" \
  VM_INTEGRATION_LIBRARY_ROOT_DIGEST="$REFERENCE_TEST_DIGEST" \
  library_amd64_root_reference)
expected_reference="$REFERENCE_TEST_REPOSITORY/library-ubuntu-26.04-amd64@$REFERENCE_TEST_DIGEST"
if [[ "$reference" != "$expected_reference" ]]; then
  printf 'Reusable-library digest reference is not a flat NVCR repository.\n' >&2
  printf '  expected reference: %s\n' "$expected_reference" >&2
  printf '  actual reference: %s\n' "$reference" >&2
  exit 1
fi

checksum_count=0
while IFS= read -r template; do
  while IFS= read -r checksum_line; do
    checksum_count=$((checksum_count + 1))
    if [[ "$checksum_line" == *'var.vm_parent_checksum'* \
        || "$checksum_line" == *'"file:https://'* ]]; then
      continue
    fi
    printf 'Integration Packer image uses a fixed external checksum: %s\n' \
      "$template" >&2
    printf '  checksum declaration: %s\n' "$checksum_line" >&2
    printf '  hint: use the source-local checksum manifest or vm_parent_checksum\n' >&2
    exit 1
  done < <(grep -E '^[[:space:]]*iso_checksum[[:space:]]*=' "$template" || true)
done < <(find "$INTEGRATION_DIR/roots" "$INTEGRATION_DIR/bases" \
  "$INTEGRATION_DIR/tests" -type f -name 'Image.pkr.hcl' -print | sort)
if (( checksum_count == 0 )); then
  printf 'Integration Packer image checksum declarations are missing.\n' >&2
  exit 1
fi

for template in \
    "$INTEGRATION_DIR/tests/command-pxe/images/bmc/Image.pkr.hcl" \
    "$INTEGRATION_DIR/tests/command-pxe/images/target/Image.pkr.hcl" \
    "$INTEGRATION_DIR/tests/power-control/images/node/Image.pkr.hcl" \
    "$INTEGRATION_DIR/tests/dynamic-network-attachments/images/node/Image.pkr.hcl" \
    "$INTEGRATION_DIR/tests/network-pairing/images/node/Image.pkr.hcl"; do
  for contract in \
      'vm_from = "library/ubuntu-26.04-amd64:latest"' \
      'iso_url[[:space:]]*=[[:space:]]*var.vm_parent_url' \
      'iso_checksum[[:space:]]*=[[:space:]]*var.vm_parent_checksum' \
      'use_backing_file[[:space:]]*=[[:space:]]*true' \
      'skip_compaction[[:space:]]*=[[:space:]]*true'; do
    if grep -Eq "$contract" "$template"; then
      continue
    fi
    printf 'L0 image does not derive from the reusable AMD64 root: %s\n' \
      "$template" >&2
    printf '  missing requirement: %s\n' "$contract" >&2
    exit 1
  done
done

for setup in devices simple-pxe command-pxe oci-registry registry-transfer power-control dynamic-network-attachments \
    stack-network-link network-pairing; do
  setup_script="$INTEGRATION_DIR/tests/$setup/setup.sh"
  if grep -Fq 'pull_amd64_library_root' "$setup_script"; then
    continue
  fi
  printf 'L0 setup does not pull the digest-pinned reusable AMD64 root: %s\n' \
    "$setup_script" >&2
  exit 1
done

readonly REGISTRY_SSH_KEY_MAPPING=$'      VM_SSH_AUTHORIZED_KEY:\n        valueFrom:\n          env: VM_INTEGRATION_SSH_AUTHORIZED_KEY'
for test in oci-registry registry-transfer; do
  stack_file="$INTEGRATION_DIR/tests/$test/vm.yaml"
  if grep -Fq -- "$REGISTRY_SSH_KEY_MAPPING" "$stack_file"; then
    continue
  fi
  printf 'Registry L0 stack does not map the host SSH key to the reusable-root guest contract: %s\n' \
    "$stack_file" >&2
  printf '  expected guest key: VM_SSH_AUTHORIZED_KEY\n' >&2
  printf '  expected host key: VM_INTEGRATION_SSH_AUTHORIZED_KEY\n' >&2
  exit 1
done

for file in \
    "$INTEGRATION_DIR/bases/ubuntu-26.04/Image.pkr.hcl" \
    "$INTEGRATION_DIR/bases/ubuntu-26.04/provision.sh" \
    "$INTEGRATION_DIR/bases/rocky-10.2/Image.pkr.hcl" \
    "$INTEGRATION_DIR/bases/rocky-10.2/provision.sh"; do
  if grep -Eq 'vm-vsock-ssh|VSOCK-LISTEN:22' "$file"; then
    printf 'Native-vsock L1 image configures a second AF_VSOCK SSH listener: %s\n' \
      "$file" >&2
    exit 1
  fi
done

for file in \
    "$INTEGRATION_DIR/bases/debian-13/Image.pkr.hcl" \
    "$INTEGRATION_DIR/bases/rocky-10.2/Image.pkr.hcl" \
    "$INTEGRATION_DIR/bases/ubuntu-22.04/Image.pkr.hcl" \
    "$INTEGRATION_DIR/bases/ubuntu-24.04/Image.pkr.hcl"; do
  if grep -Eq '^[[:space:]]*Requires=ssh(d)?\.service$' "$file"; then
    printf 'L1 vsock SSH bridge stops during SSH package upgrades: %s\n' \
      "$file" >&2
    exit 1
  fi
done

for contract in \
    'VM_INTEGRATION_LIBRARY_ROOT_DIGEST' \
    'remote_library_repository "$LIBRARY_AMD64_ROOT_TAG"' \
    'image pull'; do
  if grep -Fq -- "$contract" "$INTEGRATION_DIR/scripts/lib.sh"; then
    continue
  fi
  printf 'Reusable AMD64 root pull contract is missing: %s\n' "$contract" >&2
  exit 1
done

retention_line=$(grep -nF 'Retaining failed %s topology in %s' \
  "$INTEGRATION_DIR/scripts/run-l0-acceptance.sh" | cut -d: -f1 || true)
destroy_line=$(grep -nF '"$test_dir/destroy.sh"' \
  "$INTEGRATION_DIR/scripts/run-l0-acceptance.sh" | head -n 1 | cut -d: -f1 || true)
if [[ -z "$retention_line" || -z "$destroy_line" \
    || "$retention_line" -ge "$destroy_line" ]]; then
  printf 'L0 failure retention must precede destructive test cleanup.\n' >&2
  exit 1
fi

for contract in \
    'readonly ACCELERATION="$(host_acceleration)"' \
    '--acceleration "$ACCELERATION"'; do
  if grep -Fq -- "$contract" "$INTEGRATION_DIR/scripts/run-l0-acceptance.sh"; then
    continue
  fi
  printf 'L0 acceleration result contract is missing: %s\n' "$contract" >&2
  exit 1
done
if grep -Fq -- '--acceleration kvm' \
    "$INTEGRATION_DIR/scripts/run-l0-acceptance.sh"; then
  printf 'L0 acceptance result metadata must not hard-code KVM.\n' >&2
  exit 1
fi

for contract in \
    'host setup --apply --user-id 1000' \
    'stage_l1_vm_binary' \
    '/usr/local/bin/vm host setup' \
    'run_l1_host_setup' \
    'readonly ACCELERATION="$(host_acceleration)"' \
    '--acceleration "$ACCELERATION"' \
    'if [[ "$base" == rocky-* ]]' \
    'for cycle in 1 2; do' \
    '/usr/local/bin/vm setup' \
    '/usr/local/bin/vm doctor' \
    'systemctl --user is-active --quiet vm-daemon.service' \
    'test -S "$socket_path"' \
    '/usr/local/bin/vm network list'; do
  if grep -Fq -- "$contract" "$INTEGRATION_DIR/scripts/run-l1-compat.sh"; then
    continue
  fi
  printf 'L1 compatibility contract is missing: %s\n' "$contract" >&2
  exit 1
done
if grep -Fq -- 'retry_vm_shell_on_disconnect' \
    "$INTEGRATION_DIR/scripts/run-l1-compat.sh"; then
  printf 'L1 compatibility must not replay mutating host setup after an ambiguous shell disconnect.\n' >&2
  exit 1
fi
if grep -Eq -- 'integration/tests|/usr/local/bin/vm image|stack up --build' \
    "$INTEGRATION_DIR/scripts/run-l1-compat.sh"; then
  printf 'L1 compatibility must not run functional acceptance or guest-image work.\n' >&2
  exit 1
fi
if grep -Fq -- '--acceleration kvm' \
    "$INTEGRATION_DIR/scripts/run-l1-compat.sh"; then
  printf 'L1 compatibility result metadata must not hard-code KVM.\n' >&2
  exit 1
fi

for base in debian-13 ubuntu-22.04 ubuntu-24.04 ubuntu-26.04; do
  provision="$INTEGRATION_DIR/bases/$base/provision.sh"
  if grep -Eqi -- 'packer|qemu|ipxe|wireguard|gcc-aarch64' "$provision"; then
    printf 'Automatic-setup compatibility base preinstalls vm dependencies: %s\n' \
      "$provision" >&2
    exit 1
  fi
done

bash "$INTEGRATION_DIR/scripts/check-l1-image-packages.sh"

readonly ROCKY_ROOT_TEMPLATE="$INTEGRATION_DIR/roots/rocky-10.2/Image.pkr.hcl"
readonly ROCKY_CHILD_TEMPLATE="$INTEGRATION_DIR/bases/rocky-10.2/Image.pkr.hcl"
for template in "$ROCKY_ROOT_TEMPLATE" "$ROCKY_CHILD_TEMPLATE"; do
  if grep -Eq '^[[:space:]]*cpu_model[[:space:]]*=[[:space:]]*"max"' "$template"; then
    continue
  fi
  printf 'Rocky 10.2 Packer template does not use its required CPU model: %s\n' \
    "$template" >&2
  exit 1
done
if ! grep -Eq '^[[:space:]]*vm_cpu_model[[:space:]]*=[[:space:]]*"max"' \
    "$ROCKY_ROOT_TEMPLATE"; then
  printf 'Rocky 10.2 root image does not publish its required CPU model: %s\n' \
    "$ROCKY_ROOT_TEMPLATE" >&2
  exit 1
fi

validation_state="$INTEGRATION_DIR/.work/check/state"
validation_root="$INTEGRATION_DIR/.work/check"
install -d -m 0700 "$validation_root" "$validation_state"
start_vm_daemon "$REPOSITORY_DIR/build/bin/vm" "$validation_root/vm-daemon.log"
trap stop_vm_daemon EXIT
mapfile -t bases < <(integration_bases)
mapfile -t tests < <(integration_test_definitions)
for test in "${tests[@]}"; do
  validate_test_definition "$test"
done
for base in "${bases[@]}"; do
  root_template="$INTEGRATION_DIR/roots/$base/Image.pkr.hcl"
  if ! grep -Eq 'cloud-init status --wait' "$root_template"; then
    printf 'Root Packer template does not wait for cloud-init: %s\n' \
      "$root_template" >&2
    exit 1
  fi
  child_template="$INTEGRATION_DIR/bases/$base/Image.pkr.hcl"
  for contract in \
      'iso_url[[:space:]]*=[[:space:]]*var.vm_parent_url' \
      'iso_checksum[[:space:]]*=[[:space:]]*var.vm_parent_checksum' \
      'use_backing_file[[:space:]]*=[[:space:]]*true' \
      'skip_compaction[[:space:]]*=[[:space:]]*true'; do
    if ! grep -Eq "$contract" "$child_template"; then
      printf 'Layered Packer contract is missing from %s: %s\n' \
        "$child_template" "$contract" >&2
      exit 1
    fi
  done
  "$REPOSITORY_DIR/build/bin/vm" --state-dir "$validation_state" \
    stack validate -f "$INTEGRATION_DIR/bases/$base/vm.yaml"
done
for test in "${tests[@]}"; do
  while IFS= read -r stack_file; do
    "$REPOSITORY_DIR/build/bin/vm" --state-dir "$validation_state" \
      stack validate -f "$stack_file"
  done < <(find "$INTEGRATION_DIR/tests/$test" -maxdepth 1 \
    -type f -name '*.yaml' -print | sort)
done

printf 'Integration harness validation passed as uid %s.\n' "$(id -u)"

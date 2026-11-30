#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
fixture=$(mktemp -d)
readonly fixture
cleanup() {
  rm -rf -- "$fixture"
}
trap cleanup EXIT

fail() {
  printf 'Reusable-library fingerprint regression failed\n' >&2
  printf '  reason: %s\n' "$1" >&2
  return 1
}

write_fixture_file() {
  local relative=$1 content=${2:-fixture}
  install -d -m 0755 "$(dirname -- "$fixture/$relative")"
  printf '%s\n' "$content" > "$fixture/$relative"
}

for relative in \
    integration/scripts/build-library.sh \
    integration/scripts/lib.sh \
    integration/Dockerfile \
    integration/Justfile \
    .github/actions/prep-environment/action.yml \
    .github/workflows/library-acceptance.yml \
    Justfile \
    install_just.sh \
    go.mod \
    go.sum \
    tools/builder/go.mod \
    tools/builder/go.sum \
    tools/builder/main.go \
    tools/builder/hash.go \
    tools/builder/plan.go \
    tools/builder/plan_test.go \
    library/.Just \
    library/process-cleanup.sh \
    library/run-test.sh \
    library/test-helpers.sh \
    library/runtime/first-boot.sh \
    library/runtime/install-component.sh \
    library/runtime/vm-guest-environment.service \
    library/roots/ubuntu-26.04-amd64/build/Image.pkr.hcl \
    library/roots/ubuntu-26.04-arm64/build/Image.pkr.hcl \
    library/network/dhcp/install.sh \
    library/network/dhcp/first-boot.sh \
    library/network/dhcp/build/Image.pkr.hcl \
    library/sibling/build/Image.pkr.hcl \
    library/network/dhcp/tests/leases/vm.yaml \
    library/network/dhcp/tests/leases/test.sh \
    library/sibling/tests/services/vm.yaml \
    library/sibling/tests/services/test.sh \
    library/roots/ubuntu-26.04-amd64/tests/boots/vm.yaml \
    library/roots/ubuntu-26.04-amd64/tests/boots/test.sh \
    library/roots/ubuntu-26.04-arm64/tests/boots/vm.yaml \
    library/roots/ubuntu-26.04-arm64/tests/boots/test.sh \
    library/tests/network-stack/vm.yaml \
    library/tests/network-stack/test.sh \
    docs/unrelated.md; do
  write_fixture_file "$relative"
done
write_fixture_file library/catalog.yaml 'version: "0.2"
images:
  ubuntu-26.04-amd64:
    source: roots/ubuntu-26.04-amd64/build
    test: roots/ubuntu-26.04-amd64/boots
  ubuntu-26.04-arm64:
    source: roots/ubuntu-26.04-arm64/build
    test: roots/ubuntu-26.04-arm64/boots
  dhcp-amd64:
    source: network/dhcp/build
    parent: ubuntu-26.04-amd64
    test: network/dhcp/leases
  sibling:
    source: sibling/build
    parent: ubuntu-26.04-arm64
    test: sibling/services
tests:
  roots/ubuntu-26.04-amd64/boots:
    source: roots/ubuntu-26.04-amd64/tests/boots
    images: [ubuntu-26.04-amd64]
  roots/ubuntu-26.04-arm64/boots:
    source: roots/ubuntu-26.04-arm64/tests/boots
    images: [ubuntu-26.04-arm64]
  network/dhcp/leases:
    source: network/dhcp/tests/leases
    images: [ubuntu-26.04-amd64, dhcp-amd64]
  sibling/services:
    source: sibling/tests/services
    images: [sibling]
  network-stack:
    source: tests/network-stack
    images: [ubuntu-26.04-amd64, dhcp-amd64]
    after_all: true'
write_fixture_file library/roots/ubuntu-26.04-amd64/build/Image.pkr.hcl $'locals {\n  vm_name = "library/ubuntu-26.04-amd64"\n}'
write_fixture_file library/roots/ubuntu-26.04-arm64/build/Image.pkr.hcl $'locals {\n  vm_name = "library/ubuntu-26.04-arm64"\n}'
write_fixture_file library/network/dhcp/build/Image.pkr.hcl $'locals {\n  vm_name        = "library/dhcp-amd64"\n  vm_from        = "library/ubuntu-26.04-amd64:latest"\n  vm_input_paths = ["runtime"]\n}'
write_fixture_file library/sibling/build/Image.pkr.hcl $'locals {\n  vm_name = "library/sibling"\n  vm_from = "library/ubuntu-26.04-arm64:latest"\n}'
install -d -m 0755 "$fixture/scripts" "$fixture/integration/scripts"
cp "$REPOSITORY_DIR/scripts/library-ci.sh" "$fixture/scripts/library-ci.sh"
cp "$REPOSITORY_DIR/integration/scripts/library-reference.sh" \
  "$fixture/integration/scripts/library-reference.sh"

fingerprint() {
  VM_LIBRARY_CI_REPOSITORY_DIR="$fixture" \
    VM_LIBRARY_CATALOG_TOOL="$REPOSITORY_DIR/build/bin/vm-library" \
    VM_LIBRARY_BUILDER_TOOL="$REPOSITORY_DIR/build/bin/library-builder" \
    "$REPOSITORY_DIR/scripts/library-ci.sh" "$@"
}

amd64_root_before=$(fingerprint image-fingerprint ubuntu-26.04-amd64)
dhcp_before=$(fingerprint image-fingerprint dhcp-amd64)
sibling_before=$(fingerprint image-fingerprint sibling)
dhcp_test_before=$(fingerprint test-fingerprint network/dhcp/leases)
sibling_test_before=$(fingerprint test-fingerprint sibling/services)
composition_test_before=$(fingerprint test-fingerprint network-stack)

printf 'changed documentation\n' >> "$fixture/docs/unrelated.md"
[[ "$(fingerprint image-fingerprint dhcp-amd64)" == "$dhcp_before" ]] \
  || fail 'an unrelated documentation change altered an image fingerprint'
[[ "$(fingerprint test-fingerprint network/dhcp/leases)" == "$dhcp_test_before" ]] \
  || fail 'an unrelated documentation change altered a test fingerprint'

printf 'changed composition workflow\n' >> "$fixture/.github/workflows/library-acceptance.yml"
[[ "$(fingerprint test-fingerprint network/dhcp/leases)" != "$dhcp_test_before" ]] \
  || fail 'a publication-workflow change did not alter a per-image test fingerprint'
[[ "$(fingerprint test-fingerprint sibling/services)" != "$sibling_test_before" ]] \
  || fail 'a publication-workflow change did not alter every per-image test fingerprint'
[[ "$(fingerprint test-fingerprint network-stack)" != "$composition_test_before" ]] \
  || fail 'a publication-workflow change did not alter the after-all test fingerprint'

dhcp_test_before=$(fingerprint test-fingerprint network/dhcp/leases)
sibling_test_before=$(fingerprint test-fingerprint sibling/services)
printf 'changed test\n' >> "$fixture/library/network/dhcp/tests/leases/test.sh"
dhcp_after_test=$(fingerprint image-fingerprint dhcp-amd64)
dhcp_test_after=$(fingerprint test-fingerprint network/dhcp/leases)
sibling_test_after=$(fingerprint test-fingerprint sibling/services)
[[ "$dhcp_after_test" == "$dhcp_before" ]] \
  || fail 'a test-only change altered its image fingerprint'
[[ "$dhcp_test_after" != "$dhcp_test_before" ]] \
  || fail 'a test-only change did not alter its test fingerprint'
[[ "$sibling_test_after" == "$sibling_test_before" ]] \
  || fail 'a test-only change altered an unrelated test fingerprint'

root_before_child=$(fingerprint image-fingerprint ubuntu-26.04-amd64)
dhcp_before_child=$(fingerprint image-fingerprint dhcp-amd64)
sibling_before_child=$(fingerprint image-fingerprint sibling)
printf 'changed child\n' >> "$fixture/library/network/dhcp/install.sh"
[[ "$(fingerprint image-fingerprint ubuntu-26.04-amd64)" == "$root_before_child" ]] \
  || fail 'a child-image change altered its parent fingerprint'
[[ "$(fingerprint image-fingerprint dhcp-amd64)" != "$dhcp_before_child" ]] \
  || fail 'a child-image change did not alter its image fingerprint'
[[ "$(fingerprint image-fingerprint sibling)" == "$sibling_before_child" ]] \
  || fail 'a child-image change altered an unrelated image fingerprint'

dhcp_before_root=$(fingerprint image-fingerprint dhcp-amd64)
printf '# changed root\n' >> "$fixture/library/roots/ubuntu-26.04-amd64/build/Image.pkr.hcl"
amd64_root_after=$(fingerprint image-fingerprint ubuntu-26.04-amd64)
dhcp_after_root=$(fingerprint image-fingerprint dhcp-amd64)
sibling_after_root=$(fingerprint image-fingerprint sibling)
[[ "$amd64_root_after" != "$amd64_root_before" ]] \
  || fail 'a root change did not alter the root fingerprint'
[[ "$dhcp_after_root" != "$dhcp_before_root" ]] \
  || fail 'a root change did not alter a dependent child fingerprint'
[[ "$sibling_after_root" == "$sibling_before" ]] \
  || fail 'an AMD64 root change altered the ARM child fingerprint'

dhcp_before_harness=$(fingerprint image-fingerprint dhcp-amd64)
sibling_before_harness=$(fingerprint image-fingerprint sibling)
dhcp_test_before_harness=$(fingerprint test-fingerprint network/dhcp/leases)
sibling_test_before_harness=$(fingerprint test-fingerprint sibling/services)
printf 'changed harness\n' >> "$fixture/library/run-test.sh"
[[ "$(fingerprint image-fingerprint dhcp-amd64)" == "$dhcp_before_harness" ]] \
  || fail 'a shared test-harness change altered an image fingerprint'
[[ "$(fingerprint image-fingerprint sibling)" == "$sibling_before_harness" ]] \
  || fail 'a shared test-harness change altered an unrelated image fingerprint'
[[ "$(fingerprint test-fingerprint network/dhcp/leases)" != "$dhcp_test_before_harness" ]] \
  || fail 'a shared test-harness change did not alter an affected test fingerprint'
[[ "$(fingerprint test-fingerprint sibling/services)" != "$sibling_test_before_harness" ]] \
  || fail 'a shared test-harness change did not alter every test fingerprint'

dhcp_before_cleanup=$(fingerprint image-fingerprint dhcp-amd64)
sibling_before_cleanup=$(fingerprint image-fingerprint sibling)
dhcp_test_before_cleanup=$(fingerprint test-fingerprint network/dhcp/leases)
sibling_test_before_cleanup=$(fingerprint test-fingerprint sibling/services)
printf 'changed process cleanup\n' >> "$fixture/library/process-cleanup.sh"
[[ "$(fingerprint image-fingerprint dhcp-amd64)" == "$dhcp_before_cleanup" ]] \
  || fail 'a process-cleanup change altered an image fingerprint'
[[ "$(fingerprint image-fingerprint sibling)" == "$sibling_before_cleanup" ]] \
  || fail 'a process-cleanup change altered an unrelated image fingerprint'
[[ "$(fingerprint test-fingerprint network/dhcp/leases)" != "$dhcp_test_before_cleanup" ]] \
  || fail 'a process-cleanup change did not alter an affected test fingerprint'
[[ "$(fingerprint test-fingerprint sibling/services)" != "$sibling_test_before_cleanup" ]] \
  || fail 'a process-cleanup change did not alter every test fingerprint'

dhcp_before_builder=$(fingerprint image-fingerprint dhcp-amd64)
sibling_before_builder=$(fingerprint image-fingerprint sibling)
printf 'changed builder\n' >> "$fixture/integration/scripts/build-library.sh"
[[ "$(fingerprint image-fingerprint dhcp-amd64)" == "$dhcp_before_builder" ]] \
  || fail 'an orchestration-only builder change altered an AMD64 image fingerprint'
[[ "$(fingerprint image-fingerprint sibling)" == "$sibling_before_builder" ]] \
  || fail 'an orchestration-only builder change altered an ARM image fingerprint'

dhcp_before_runtime=$(fingerprint image-fingerprint dhcp-amd64)
sibling_before_runtime=$(fingerprint image-fingerprint sibling)
printf 'changed runtime\n' >> "$fixture/library/runtime/first-boot.sh"
[[ "$(fingerprint image-fingerprint dhcp-amd64)" != "$dhcp_before_runtime" ]] \
  || fail 'a declared shared input change did not alter its image fingerprint'
[[ "$(fingerprint image-fingerprint sibling)" == "$sibling_before_runtime" ]] \
  || fail 'a declared shared input change altered an unrelated image fingerprint'

printf 'Planner-owned reusable-library fingerprints preserve selective dependency closure.\n'

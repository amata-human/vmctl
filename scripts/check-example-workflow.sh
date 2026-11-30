#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
readonly EXAMPLE_WORKFLOW="$REPOSITORY_DIR/.github/workflows/example-tests.yml"
readonly REQUIRED_CI="$REPOSITORY_DIR/.github/workflows/ci.yml"
readonly JUSTFILE="$REPOSITORY_DIR/Justfile"

fail() {
  local summary=$1
  local context=$2
  local hint=$3

  printf '%s\n' "$summary" >&2
  printf '  %s\n' "$context" >&2
  printf '  hint: %s\n' "$hint" >&2
  return 1
}

if [[ ! -f "$EXAMPLE_WORKFLOW" ]]; then
  fail \
    'Post-merge example workflow is missing' \
    "expected path: $EXAMPLE_WORKFLOW" \
    'restore the main-only example workflow'
fi

for expected in \
  'uses: actions/setup-go@v7' \
  'go-version-file: go.mod' \
  'cache-dependency-path: go.sum'; do
  if grep -Fq -- "$expected" "$EXAMPLE_WORKFLOW"; then
    continue
  fi
  fail \
    'Post-merge example workflow does not install the repository Go toolchain' \
    "missing requirement: $expected" \
    'install the Go version from go.mod before building example dependencies'
done

if grep -Fq -- 'build/bin/vm' "$EXAMPLE_WORKFLOW"; then
  fail \
    'Post-merge example workflow uses an agent-local vm binary' \
    "workflow: $EXAMPLE_WORKFLOW" \
    'install the current vm CLI into the workflow tool PATH'
fi

if ! grep -Fq -- 'GOBIN: ${{ runner.temp }}/vm-tools/bin' "$EXAMPLE_WORKFLOW"; then
  fail \
    'Post-merge example workflow installs vm outside its tool PATH' \
    "workflow: $EXAMPLE_WORKFLOW" \
    'install vm into the same workflow tool directory added to PATH'
fi

if ! awk '
  $0 == "        run: just check-examples all" && check_line == 0 {
    check_line = NR
  }
  $0 == "        run: just install-vm" && install_line == 0 {
    install_line = NR
  }
  $0 == "        run: just test-examples all" && test_line == 0 {
    test_line = NR
  }
  END {
    exit(check_line > 0 && install_line > check_line && test_line > install_line ? 0 : 1)
  }
' "$EXAMPLE_WORKFLOW"; then
  fail \
    'Post-merge example workflow does not validate and run every example with the current vm CLI' \
    "workflow: $EXAMPLE_WORKFLOW" \
    'validate all examples, install vm into the workflow tool directory, then run all examples'
fi

if ! grep -Fq -- 'command: just check-repository' "$REQUIRED_CI"; then
  fail \
    'Required CI does not validate the example workflow build contract' \
    "workflow: $REQUIRED_CI" \
    'run just check-repository from the repository-checks matrix entry'
fi

if ! check_ci_recipe="$(awk '
  /^check-ci:/ {
    in_recipe = 1
    found_recipe = 1
    print
    next
  }
  in_recipe && /^[[:alnum:]_-]+([^:]*)?:/ {
    exit
  }
  in_recipe {
    print
  }
  END {
    exit(found_recipe ? 0 : 1)
  }
' "$JUSTFILE")"; then
  fail \
    'Local pull-request gate recipe is missing' \
    'recipe: check-ci' \
    'restore the check-ci recipe before validating example test coverage'
fi

if ! grep -Eq '(^|[[:space:]])test-examples([[:space:]]|$)' \
    <<<"$check_ci_recipe"; then
  fail \
    'Local pull-request gate does not run every focused example test' \
    'recipe: check-ci' \
    'make the generic test-examples recipe a dependency of check-ci'
fi

if grep -Eq 'examples/[^[:space:]]+/tests/[^[:space:]]+/test\.sh' \
    <<<"$check_ci_recipe"; then
  fail \
    'Local pull-request gate names an example-specific focused test' \
    'recipe: check-ci' \
    'use test-examples all so each example owns its focused test inventory'
fi

if ! check_workflows_recipe="$(awk '
  /^check-workflows:/ {
    in_recipe = 1
    found_recipe = 1
    next
  }
  in_recipe && /^[[:alnum:]_-]+([^:]*)?:/ {
    exit
  }
  in_recipe {
    print
  }
  END {
    exit(found_recipe ? 0 : 1)
  }
' "$JUSTFILE")"; then
  fail \
    'Local workflow-contract recipe is missing' \
    'recipe: check-workflows' \
    'restore the check-workflows recipe before validating example coverage'
fi

if ! grep -Fq -- 'scripts/check-example-workflow.sh' \
    <<<"$check_workflows_recipe"; then
  fail \
    'Local workflow-contract gate omits the example workflow' \
    'recipe: check-workflows' \
    'invoke scripts/check-example-workflow.sh from check-workflows'
fi

printf 'Example tests validate and run every example with the current vm CLI on PATH.\n'

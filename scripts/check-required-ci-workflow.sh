#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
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

recipe() {
  local name=$1
  awk -v header="$name:" '
    index($0, header) == 1 {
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
  ' "$JUSTFILE"
}

if [[ ! -f "$REQUIRED_CI" ]]; then
  fail \
    'Required CI workflow is missing' \
    "expected path: $REQUIRED_CI" \
    'restore the pull-request workflow'
fi

if ! short_tests=$(recipe test-short); then
  fail \
    'Canonical host-safe test recipe is missing' \
    'recipe: test-short' \
    'restore the test-short recipe used by local and CI execution'
fi

for expected in \
  'go test ./...' \
  'go -C tools/builder test ./...'; do
  if grep -Fq -- "$expected" <<<"$short_tests"; then
    continue
  fi
  fail \
    'Canonical host-safe test suite is incomplete' \
    "missing command: $expected" \
    'keep the main module and catalog builder module in test-short'
done

if ! build_job=$(awk '
  $0 == "  build-and-unit-tests:" {
    in_job = 1
    found_job = 1
  }
  in_job && $0 ~ /^  [[:alnum:]_-]+:$/ &&
      $0 != "  build-and-unit-tests:" {
    exit
  }
  in_job {
    print
  }
  END {
    exit(found_job ? 0 : 1)
  }
' "$REQUIRED_CI"); then
  fail \
    'Required CI host-safe test job is missing' \
    'job: build-and-unit-tests' \
    'restore the job that runs the canonical tests and build'
fi

if ! awk '
  $0 == "        run: ./install_just.sh" && just_line == 0 {
    just_line = NR
  }
  $0 == "        run: just test-short" && test_line == 0 {
    test_line = NR
  }
  $0 == "        run: just build" && build_line == 0 {
    build_line = NR
  }
  END {
    exit(just_line > 0 && test_line > just_line && build_line > test_line ? 0 : 1)
  }
' <<<"$build_job"; then
  fail \
    'Required CI does not use the canonical host-safe test and build recipes' \
    'job: build-and-unit-tests' \
    'install just, run just test-short, then run just build'
fi

for command in \
  'just check-fmt' \
  'just actionlint' \
  'just test-recovery' \
  'just check-static' \
  'just check-repository'; do
  if grep -Fq -- "command: $command" "$REQUIRED_CI"; then
    continue
  fi
  fail \
    'Required CI bypasses a canonical repository check' \
    "missing matrix command: $command" \
    'invoke every repository-owned check through its Just recipe'
done

if grep -Eq '^ +(command|run): (go (test|build|vet)|\./scripts/|scripts/)' \
    "$REQUIRED_CI"; then
  fail \
    'Required CI invokes a repository operation directly' \
    "workflow: $REQUIRED_CI" \
    'expose the operation as a Just recipe and invoke that recipe from CI'
fi

if ! workflow_checks=$(recipe check-workflows); then
  fail \
    'Canonical workflow-contract recipe is missing' \
    'recipe: check-workflows' \
    'restore the local entry point for workflow contract validation'
fi
if ! grep -Fq -- 'scripts/check-required-ci-workflow.sh' \
    <<<"$workflow_checks"; then
  fail \
    'Workflow contract checks omit Required CI' \
    'recipe: check-workflows' \
    'run scripts/check-required-ci-workflow.sh from check-workflows'
fi

printf 'Required CI uses canonical Just recipes and includes catalog builder tests.\n'

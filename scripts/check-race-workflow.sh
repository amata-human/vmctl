#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
readonly REQUIRED_CI="$REPOSITORY_DIR/.github/workflows/ci.yml"
readonly RACE_WORKFLOW="$REPOSITORY_DIR/.github/workflows/race.yml"
readonly RELEASE_WORKFLOW="$REPOSITORY_DIR/.github/workflows/release.yml"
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

if [[ ! -f "$RACE_WORKFLOW" ]]; then
  fail \
    'Post-merge race workflow is missing' \
    "expected path: $RACE_WORKFLOW" \
    'restore the main-only race workflow'
fi

if grep -Eq '(^|[[:space:]])(go test[[:space:]]+-race|just[[:space:]]+test-race)([[:space:]]|$)' "$REQUIRED_CI"; then
  fail \
    'Required pull-request CI includes the race suite' \
    "workflow: $REQUIRED_CI" \
    'keep the race suite in the post-merge workflow'
fi

if ! check_ci_recipe="$(awk '
  /^check-ci:/ {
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
    'Local pull-request gate recipe is missing' \
    'recipe: check-ci' \
    'restore the check-ci recipe before validating race placement'
fi

if grep -Eq '(^|[[:space:]])(go test[[:space:]]+-race|just[[:space:]]+test-race)([[:space:]]|$)' <<<"$check_ci_recipe"; then
  fail \
    'Local pull-request gate includes the race suite' \
    'recipe: check-ci' \
    'run race detection through just test-race instead'
fi

for expected in \
  '  push:' \
  '      - main' \
  '  workflow_dispatch:' \
  '    timeout-minutes: 45' \
  '        run: just test-race'; do
  if grep -Fq -- "$expected" "$RACE_WORKFLOW"; then
    continue
  fi

  fail \
    'Post-merge race workflow is incomplete' \
    "missing requirement: $expected" \
    'run just test-race after pushes to main, allow manual dispatch, and retain the 45-minute job budget'
done

for contract in \
    '    go test -race -timeout 30m ./...' \
    ' test -race -timeout 30m ./...; done'; do
  if ! grep -Fq -- "$contract" "$JUSTFILE"; then
    fail \
      'Race tests do not allow the complete package suite to finish' \
      "missing recipe command: $contract" \
      'retain the 30-minute per-package race timeout within the 45-minute CI job'
  fi
done

if grep -Eq '^  (pull_request|merge_group):' "$RACE_WORKFLOW"; then
  fail \
    'Post-merge race workflow has a merge-gating trigger' \
    "workflow: $RACE_WORKFLOW" \
    'remove pull_request and merge_group triggers from the race workflow'
fi

if ! awk '
  $0 == "        run: just check-ci" && core_line == 0 {
    core_line = NR
  }
  $0 == "        run: just test-race" && race_line == 0 {
    race_line = NR
  }
  END {
    exit(core_line > 0 && race_line > core_line ? 0 : 1)
  }
' "$RELEASE_WORKFLOW"; then
  fail \
    'Release validation does not retain race coverage' \
    "workflow: $RELEASE_WORKFLOW" \
    'run just test-race after just check-ci for tagged releases'
fi

if ! grep -Fq -- 'command: just check-repository' "$REQUIRED_CI"; then
  fail \
    'Required CI does not validate race workflow placement' \
    "workflow: $REQUIRED_CI" \
    'run just check-repository from the repository-checks matrix entry'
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
    'restore the check-workflows recipe before validating race placement'
fi

if ! grep -Fq -- 'scripts/check-race-workflow.sh' \
    <<<"$check_workflows_recipe"; then
  fail \
    'Local workflow-contract gate omits the race workflow' \
    'recipe: check-workflows' \
    'invoke scripts/check-race-workflow.sh from check-workflows'
fi

printf 'Race tests run after main updates and releases, outside the pull-request gate.\n'

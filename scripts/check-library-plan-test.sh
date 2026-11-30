#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
fixture=$(mktemp -d)
readonly fixture
cleanup_fixture() {
  rm -rf -- "$fixture"
}
trap cleanup_fixture EXIT

mkdir -p -- "$fixture/build/bin" "$fixture/library/alpha/build"
export VM_LIBRARY_PLAN_TEST_CALL_LOG="$fixture/builder-calls"
export VM_LIBRARY_PLAN_REPOSITORY_DIR="$fixture"

cat >"$fixture/build/bin/library-builder" <<'BUILDER'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$VM_LIBRARY_PLAN_TEST_CALL_LOG"
if [[ "${*: -1}" != plan ]]; then
  printf 'unexpected builder command: %s\n' "$*" >&2
  exit 2
fi
cat <<'JSON'
{
  "schema_version": 1,
  "maximum_layer": 6,
  "nodes": [
    {"name":"library/alpha","build_directory":"alpha/build","recipe":"alpha/build/Image.pkr.hcl","layer":0,"inputs":[],"input_hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
  ],
  "layers": []
}
JSON
BUILDER

cat >"$fixture/build/bin/vm-library" <<'CATALOG'
#!/usr/bin/env bash
set -euo pipefail
case "${3:-}" in
  images)
    printf 'alpha\n'
    ;;
  image)
    case "${5:-}" in
      source) printf '%s/library/alpha/build\n' "$VM_LIBRARY_PLAN_REPOSITORY_DIR" ;;
      parent) ;;
      *) exit 2 ;;
    esac
    ;;
  *) exit 2 ;;
esac
CATALOG
chmod +x -- "$fixture/build/bin/library-builder" "$fixture/build/bin/vm-library"

output=$(bash "$SCRIPT_DIR/check-library-plan.sh")
if [[ "$output" != "Library build plan and acceptance metadata agree." ]]; then
  printf 'Library plan gate returned unexpected output\n' >&2
  printf '  output: %s\n' "$output" >&2
  exit 1
fi

mapfile -t calls <"$VM_LIBRARY_PLAN_TEST_CALL_LOG"
if [[ ${#calls[@]} -ne 1 || "${calls[0]}" != "--library-dir $fixture/library plan" ]]; then
  printf 'Library plan gate invoked the planner more than once\n' >&2
  printf '  calls: %s\n' "${calls[*]:-none}" >&2
  printf '  hint: materialize one JSON plan and query its node fields locally\n' >&2
  exit 1
fi

printf 'Library plan gate calculates one reusable plan.\n'

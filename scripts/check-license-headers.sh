#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly REPOSITORY_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
readonly COPYRIGHT='SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.'
readonly LICENSE_ID='SPDX-License-Identifier: MIT'

line() {
  sed -n "${2}p" "$1"
}

report_missing() {
  printf 'Missing or misplaced MIT header: %s\n' \
    "${1#"$REPOSITORY_DIR"/}" >&2
  return 1
}

check_hash_header() {
  local file=$1 offset=0
  if [[ "$(line "$file" 1)" == '#!'* ]] \
      || [[ "$(line "$file" 1)" == '# syntax='* ]]; then
    offset=1
  fi
  [[ "$(line "$file" $((offset + 1)))" == "# $COPYRIGHT" ]] \
    && [[ "$(line "$file" $((offset + 2)))" == "# $LICENSE_ID" ]]
}

check_slash_header() {
  local file=$1
  [[ "$(line "$file" 1)" == "// $COPYRIGHT" ]] \
    && [[ "$(line "$file" 2)" == "// $LICENSE_ID" ]]
}

check_frr_header() {
  local file=$1
  # FRR's native configuration uses exclamation-mark comments.
  check_hash_header "$file" || {
    [[ "$(line "$file" 1)" == "! $COPYRIGHT" ]] \
      && [[ "$(line "$file" 2)" == "! $LICENSE_ID" ]]
  }
}

check_sidecar_header() {
  local file=$1
  [[ "$(line "$file" 1)" == "$COPYRIGHT" ]] \
    && [[ "$(line "$file" 2)" == "$LICENSE_ID" ]]
}

check_markdown_header() {
  local file=$1
  [[ "$(line "$file" 1)" == '<!--' ]] \
    && [[ "$(line "$file" 2)" == "$COPYRIGHT" ]] \
    && [[ "$(line "$file" 3)" == "$LICENSE_ID" ]] \
    && [[ "$(line "$file" 4)" == '-->' ]]
}

check_skill_header() {
  local file=$1
  [[ "$(line "$file" 1)" == '---' ]] \
    && [[ "$(line "$file" 2)" == "# $COPYRIGHT" ]] \
    && [[ "$(line "$file" 3)" == "# $LICENSE_ID" ]]
}

check_sql_header() {
  local file=$1
  [[ "$(line "$file" 1)" == "-- $COPYRIGHT" ]] \
    && [[ "$(line "$file" 2)" == "-- $LICENSE_ID" ]]
}

source_files() {
  find "$REPOSITORY_DIR" \
    \( -path "$REPOSITORY_DIR/.git" \
      -o -path "$REPOSITORY_DIR/.state" \
      -o -path "$REPOSITORY_DIR/build" \
      -o -path "$REPOSITORY_DIR/integration/.work" \) -prune \
    -o -type f \
    \( -name '*.go' -o -name '*.sh' -o -name '*.py' \
      -o -name '*.yaml' -o -name '*.yml' -o -name '*.hcl' \
      -o -name '*.md' -o -name '*.sql' -o -name '*.service' \
      -o -name '*.conf' -o -name '*.network' -o -name '*.in' \
      -o -name '*.ipxe' -o -name '*.toml' -o -name '*.html' \
      -o -name Dockerfile -o -name Justfile \) \
    -print0
  printf '%s\0' "$REPOSITORY_DIR/packaging/apparmor/usr.local.bin.vm"
}

status=0
while IFS= read -r -d '' file; do
  # The closed-contributions policy is a complete single-line document.
  if [[ "$file" == "$REPOSITORY_DIR/CONTRIBUTING.md" ]] \
      && [[ "$(cat -- "$file")" == 'This project is currently not accepting contributions.' ]]; then
    continue
  fi
  # JSON cannot carry comments, and upstream fixtures must stay byte-for-byte
  # intact. An adjacent SPDX sidecar records their license without changing them.
  if [[ -f "$file.license" ]]; then
    check_sidecar_header "$file.license" || { report_missing "$file.license"; status=1; }
    continue
  fi
  case "$file" in
    */frr.conf)
      check_frr_header "$file" || { report_missing "$file"; status=1; }
      ;;
    *.go)
      check_slash_header "$file" || { report_missing "$file"; status=1; }
      ;;
    */SKILL.md)
      check_skill_header "$file" || { report_missing "$file"; status=1; }
      ;;
    *.md|*.html)
      check_markdown_header "$file" || { report_missing "$file"; status=1; }
      ;;
    *.sql)
      check_sql_header "$file" || { report_missing "$file"; status=1; }
      ;;
    *)
      check_hash_header "$file" || { report_missing "$file"; status=1; }
      ;;
  esac
done < <(source_files)

if [[ "$(line "$REPOSITORY_DIR/LICENSE" 1)" \
    != 'Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.' ]]; then
  printf 'LICENSE is missing the NVIDIA copyright notice.\n' >&2
  status=1
fi

if [[ "$status" != 0 ]]; then
  exit "$status"
fi
printf 'MIT license headers are complete.\n'

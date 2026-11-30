#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

remote_library_repository() {
  local image=$1 logical_name repository_name
  : "${NVCR_REPOSITORY:?NVCR_REPOSITORY must name the NVCR repository}"
  case "$image" in
    library/*) ;;
    *)
      printf 'Invalid reusable-library image tag: %s\n' "$image" >&2
      return 1
      ;;
  esac
  # The local slash is a catalog namespace. NVCR repositories must remain a
  # single path component beneath the configured organization or team. A
  # doubled hyphen is an unambiguous encoded slash because catalog segments
  # permit only single punctuation separators.
  logical_name=${image#library/}
  if [[ ! "$logical_name" =~ ^[a-z0-9]+([.-][a-z0-9]+)*(/[a-z0-9]+([.-][a-z0-9]+)*)*$ ]]; then
    printf 'Invalid reusable-library image tag: %s\n' "$image" >&2
    return 1
  fi
  repository_name=${logical_name//\//--}
  printf '%s/library-%s\n' "${NVCR_REPOSITORY%/}" "$repository_name"
}

remote_library_tag_reference() {
  local image=$1 repository
  : "${VM_INTEGRATION_LIBRARY_TAG:?VM_INTEGRATION_LIBRARY_TAG must name a library image tag}"
  repository=$(remote_library_repository "$image") || return
  printf '%s:%s\n' "$repository" "$VM_INTEGRATION_LIBRARY_TAG"
}

remote_library_digest_reference() {
  local image=$1 digest=$2 repository
  if [[ ! "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
    printf 'Invalid reusable-library manifest digest for %s: %s\n' \
      "$image" "$digest" >&2
    return 1
  fi
  repository=$(remote_library_repository "$image") || return
  printf '%s@%s\n' "$repository" "$digest"
}

remote_library_reference() {
  local image=$1 mapping_file=${VM_INTEGRATION_LIBRARY_DIGESTS_FILE:-}
  local mapped_image digest matched_digest= match_count=0
  if [[ -z "$mapping_file" ]]; then
    remote_library_tag_reference "$image"
    return
  fi
  if [[ ! -f "$mapping_file" ]]; then
    printf 'Reusable-library digest mapping is missing: %s\n' "$mapping_file" >&2
    return 1
  fi
  while IFS=$'\t' read -r mapped_image digest; do
    [[ -n "$mapped_image" ]] || continue
    if [[ "$mapped_image" != "$image" ]]; then
      continue
    fi
    match_count=$((match_count + 1))
    matched_digest=$digest
  done <"$mapping_file"
  if (( match_count != 1 )); then
    printf 'Reusable-library digest mapping must contain exactly one entry for %s\n' \
      "$image" >&2
    printf '  mapping file: %s\n' "$mapping_file" >&2
    printf '  matching entries: %s\n' "$match_count" >&2
    return 1
  fi
  remote_library_digest_reference "$image" "$matched_digest"
}

#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu

if [ "$#" -ne 1 ] && { [ "$#" -ne 2 ] || [ "$2" != --local ]; } && { [ "$#" -ne 3 ] || [ "$2" != --archive ]; }; then
  echo "usage: $0 IMAGE_REFERENCE [--local | --archive OUTPUT.tar]" >&2
  exit 2
fi

image_reference=$1
case "$image_reference" in
  *[!A-Za-z0-9._:/@-]*|'')
    echo "invalid bmc-mock image reference" >&2
    exit 2
    ;;
esac

if [ -n "${BMC_MOCK_PLATFORM:-}" ]; then
  bmc_mock_platform=$BMC_MOCK_PLATFORM
else
  case "$(uname -m)" in
    x86_64|amd64) bmc_mock_platform=linux/amd64 ;;
    aarch64|arm64) bmc_mock_platform=linux/arm64 ;;
    *)
      echo "unsupported bmc-mock build architecture: $(uname -m)" >&2
      exit 1
      ;;
  esac
fi
case "$bmc_mock_platform" in
  linux/amd64|linux/arm64) ;;
  *) echo "BMC_MOCK_PLATFORM must be linux/amd64 or linux/arm64" >&2; exit 2 ;;
esac

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
. "$script_dir/source.env"

engine=${BMC_MOCK_CONTAINER_ENGINE:-docker}
case $engine in docker|podman) ;; *) echo 'unsupported BMC container engine' >&2; exit 2;; esac
for command_name in curl sha256sum tar patch "$engine"; do
  command -v "$command_name" >/dev/null 2>&1 || {
    echo "required command is unavailable: $command_name" >&2
    exit 1
  }
done

work_dir=$(mktemp -d /tmp/vm-bmc-mock-build.XXXXXX)
[ -n "$work_dir" ] || {
  echo "could not create bmc-mock build directory" >&2
  exit 1
}
cleanup_dir=$work_dir
trap 'rm -rf -- "$cleanup_dir"' EXIT HUP INT TERM

archive=$work_dir/infra-controller.tar.gz
curl --fail --location --silent --show-error \
  "$BMC_MOCK_UPSTREAM_ARCHIVE_URL" \
  --output "$archive"
printf '%s  %s\n' "$BMC_MOCK_UPSTREAM_ARCHIVE_SHA256" "$archive" | \
  sha256sum --check
tar -xzf "$archive" -C "$work_dir"

source_dir=$work_dir/infra-controller-$BMC_MOCK_UPSTREAM_COMMIT
[ -f "$source_dir/crates/bmc-mock/Dockerfile" ] || {
  echo "pinned archive is missing crates/bmc-mock/Dockerfile" >&2
  exit 1
}
for patch_file in \
  persistent-libvirt-boot-order.patch \
  once-libvirt-boot-override.patch \
  dpu-config-media.patch \
  boot-once-virtual-media.patch \
  hpe-warm-reset.patch; do
  patch --batch --fuzz=0 --directory "$source_dir" -p1 \
    <"$script_dir/$patch_file"
done

short_commit=$(printf '%s' "$BMC_MOCK_UPSTREAM_COMMIT" | cut -c1-12)
output_archive=
publish=false
if [ "$#" -eq 3 ]; then
  output_archive=$3
  case "$output_archive" in
    *,*) echo "archive path cannot contain commas" >&2; exit 2 ;;
  esac
  mkdir -p "$(dirname -- "$output_archive")"
  set -- --load
elif [ "$#" -eq 2 ]; then
  set -- --load
else
  publish=true
  set -- --push
fi
if [ "$engine" = podman ]; then
  podman build --platform "$bmc_mock_platform" \
    --build-arg "BUILDPLATFORM=$bmc_mock_platform" \
    --build-arg "TARGETPLATFORM=$bmc_mock_platform" \
    --build-arg "TARGETARCH=${bmc_mock_platform#linux/}" \
    --build-arg "VERSION=vm-patched-$short_commit" \
    --build-arg "CI_COMMIT_SHORT_SHA=$short_commit" \
    --file "$source_dir/crates/bmc-mock/Dockerfile" \
    --tag "$image_reference" "$source_dir"
  if [ "$publish" = true ]; then podman push "$image_reference"; fi
else
  docker buildx build --platform "$bmc_mock_platform" "$@" \
    --build-arg "VERSION=vm-patched-$short_commit" \
    --build-arg "CI_COMMIT_SHORT_SHA=$short_commit" \
    --file "$source_dir/crates/bmc-mock/Dockerfile" \
    --tag "$image_reference" "$source_dir"
fi
if [ -n "$output_archive" ]; then
  "$engine" image save --output "$output_archive" "$image_reference"
fi

#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -eu

example_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

case "$(uname -m)" in
  x86_64)
    stack_file=vm-amd64.yaml
    parent_image=library/ubuntu-26.04-amd64:latest
    ;;
  aarch64|arm64)
    stack_file=vm-arm64.yaml
    parent_image=library/ubuntu-26.04-arm64:latest
    ;;
  *)
    printf 'Unsupported host architecture: %s\n' "$(uname -m)" >&2
    exit 1
    ;;
esac

if ! vm image list | awk -v image="$parent_image" 'NR > 1 { if ($2 == image) found = 1 } END { exit !found }'; then
  printf 'Required library base image is not in the local catalog: %s\n' "$parent_image" >&2
  printf 'Pull or otherwise make this published vmctl library image available, then rerun this lab.\n' >&2
  exit 1
fi

vm stack up --build -f "$example_dir/$stack_file"
vm cp "$example_dir/hello.yaml" microk8s:/tmp/hello.yaml
vm shell microk8s -- sudo microk8s kubectl apply -f /tmp/hello.yaml
vm shell microk8s -- sudo microk8s kubectl rollout status deployment/hello --timeout=180s
curl --fail --silent --show-error http://127.0.0.1:8889 >/dev/null
printf '%s\n' 'MicroK8s is serving nginx on http://127.0.0.1:8889'

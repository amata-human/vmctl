#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly MINIMUM_ROOT_BYTES=214748364800
readonly VM_USER_ID="$(id -u vm)"

export DEBIAN_FRONTEND=noninteractive

cloud-init status --wait
if [[ ! -c /dev/kvm || ! -r /dev/kvm || ! -w /dev/kvm ]]; then
  printf '%s\n' 'nested KVM is unavailable in the ARM64 image builder' >&2
  exit 1
fi

grow_output=''
if ! grow_output=$(growpart /dev/vda 1 2>&1); then
  partition_bytes=$(lsblk -bndo SIZE /dev/vda1)
  if ((partition_bytes < MINIMUM_ROOT_BYTES)); then
    printf '%s\n%s\n' 'failed to grow the root partition to 200 GiB' "$grow_output" >&2
    exit 1
  fi
  printf '%s\n' 'warning: root partition already spans the required space' >&2
fi
resize2fs /dev/vda1
root_bytes=$(df -B1 --output=size / | awk 'NR == 2 { print $1 }')
if ((root_bytes < MINIMUM_ROOT_BYTES)); then
  printf 'root filesystem is too small: %s bytes; expected at least %s\n' \
    "$root_bytes" "$MINIMUM_ROOT_BYTES" >&2
  exit 1
fi

apt-get install -y --no-install-recommends golang-go build-essential just ripgrep
(
  cd /tmp/vmctl-source
  GOTOOLCHAIN=go1.26.10 CGO_ENABLED=0 go build -buildvcs=false -trimpath \
    -o /usr/local/bin/vm ./cmd/vm
)
/usr/local/bin/vm host deps --install --build-tools --native-devices
usermod --append --groups kvm vm
loginctl enable-linger vm
/usr/local/bin/vm host setup --apply --skip-deps --device-builds --user-id "$VM_USER_ID"

test -r /dev/kvm && test -w /dev/kvm
test -r /dev/vhost-vsock && test -w /dev/vhost-vsock
case "$(uname -m)" in
  x86_64) grep -Eq '(^|[[:space:]])(vmx|svm)([[:space:]]|$)' /proc/cpuinfo ;;
  aarch64) ;;
  *) printf 'unsupported vmctl development architecture: %s\n' "$(uname -m)" >&2; exit 1 ;;
esac
id -nG vm | tr ' ' '\n' | grep -Fxq kvm
test "$(loginctl show-user vm -p Linger --value)" = yes
sudo -u vm /usr/local/bin/vm doctor
install -d -m 0755 /var/lib/vmctl-dev
printf '%s\n' 'vm doctor passed during image construction' \
  >/var/lib/vmctl-dev/doctor-passed

unexpected_vm_config=$(find / -xdev -name .vm.cfg -print -quit)
if [[ -n "$unexpected_vm_config" ]]; then
  printf 'unexpected project configuration in vmctl development image: %s\n' \
    "$unexpected_vm_config" >&2
  exit 1
fi

apt-get clean
rm -rf /var/lib/apt/lists/*
cloud-init clean --logs
rm -f /var/lib/dbus/machine-id
truncate -s 0 /etc/machine-id

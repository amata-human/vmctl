#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/lib.sh"
expected_user_directory="/run/user/$(id -u)"
[[ "$(vm_runtime_user_directory)" == "$expected_user_directory" ]]
# Verify that the generated log path falls within the actual managed policy.
python3 - "$REPOSITORY_DIR/internal/host/passt.go" "$expected_user_directory" <<'PYTEST'
import fnmatch
import re
import sys
from pathlib import Path
policy = Path(sys.argv[1]).read_text()
rule = re.search(r'const appArmorEgressLogRule = "  owner (.+) rw,"', policy).group(1)
rule = rule.replace('@{run}', '/run')
log = sys.argv[2] + '/vm/ABC/vm/' + '0' * 36 + '/' + '0' * 22 + '/passt.log'
assert fnmatch.fnmatchcase(log, rule), (log, rule)
assert len(log.replace('passt.log', 'guest-agent.sock')) <= 107
assert not fnmatch.fnmatchcase('/tmp/vm-l0.12345678/vm/id/gen/passt.log', rule)
PYTEST
work_root=$(mktemp -d /tmp/vc.XXXXXX)
# Exercise filesystem behavior in a private fixture, with the same path length.
vm_runtime_user_directory() { printf '%s\n' "$work_root"; }
trap 'rm -rf -- "$work_root"' EXIT
systemctl() { printf 'Unexpected service-manager access.\n' >&2; return 91; }
unset DBUS_SESSION_BUS_ADDRESS
export XDG_RUNTIME_DIR="$work_root/no-user-session"
prepare_l1_runtime "$work_root/config"
[[ "$XDG_RUNTIME_DIR" == "$L1_RUNTIME_DIR" && -d "$L1_RUNTIME_DIR" ]]
[[ "$L1_RUNTIME_DIR" == "$work_root/vm/"* ]]
[[ "$(stat -c '%a' "$work_root/vm")" == 700 ]]
[[ "$XDG_CONFIG_HOME" == "$work_root/config" ]]
[[ ! -e "$L1_RUNTIME_DIR/systemd" ]]
[[ "$(stat -c '%a' "$L1_RUNTIME_DIR")" == 700 ]]
# Retain launch logs before runtime cleanup, without copying identity material.
mkdir -p "$L1_RUNTIME_DIR/vm/machine/generation"
printf 'passt failure\n' > "$L1_RUNTIME_DIR/vm/machine/generation/passt.log"
printf 'qemu failure\n' > "$L1_RUNTIME_DIR/vm/machine/generation/qemu.log"
printf 'private identity\n' > "$L1_RUNTIME_DIR/vm/machine/generation/passt-process.json"
printf 'daemon failure\n' > "$work_root/daemon.log"
capture_vm_runtime_diagnostics "$work_root/diagnostics" "$work_root/daemon.log" "$L1_RUNTIME_DIR"
[[ "$(stat -c '%a' "$work_root/diagnostics/runtime-logs.tar")" == 600 ]]
cmp "$work_root/daemon.log" "$work_root/diagnostics/vm-daemon.log"
tar -tf "$work_root/diagnostics/runtime-logs.tar" | sort > "$work_root/archive-list"
printf '%s\n' vm/machine/generation/passt.log vm/machine/generation/qemu.log > "$work_root/expected-list"
cmp "$work_root/expected-list" "$work_root/archive-list"
remove_vm_runtime_directory "$L1_RUNTIME_DIR"
[[ ! -e "$L1_RUNTIME_DIR" ]]
# Exercise the 107-byte socket boundary used by large numeric user IDs.
long_user_directory="$work_root/longx"
mkdir -m 0700 "$long_user_directory"
vm_runtime_user_directory() { printf '%s\n' "$long_user_directory"; }
long_runtime=$(create_vm_runtime_directory)
[[ ${#long_runtime} == 27 ]]
python3 - "$long_runtime" <<'PYSOCKET'
import socket
import sys
from pathlib import Path
path = Path(sys.argv[1]) / 'vm' / ('0' * 36) / ('0' * 22) / 'guest-agent.sock'
assert len(str(path)) == 107
path.parent.mkdir(parents=True)
with socket.socket(socket.AF_UNIX) as sock:
    sock.bind(str(path))
PYSOCKET
remove_vm_runtime_directory "$long_runtime"
vm_runtime_user_directory() { printf '%s\n' "$work_root"; }

# Never reuse an insecure or symlinked runtime parent.
chmod 0755 "$work_root/vm"
if create_vm_runtime_directory >"$work_root/result" 2>"$work_root/error"; then
  printf 'Accepted an insecure runtime parent.\n' >&2
  exit 1
fi
printf 'VM runtime parent is unsafe\n  expected directory: %s\n  expected ownership and mode: %s:700\n  actual ownership and mode: %s:755\n' \
  "$work_root/vm" "$(id -u)" "$(id -u)" > "$work_root/expected-error"
cmp "$work_root/expected-error" "$work_root/error"
chmod 0700 "$work_root/vm"
rmdir "$work_root/vm"
mkdir -m 0700 "$work_root/other"
ln -s "$work_root/other" "$work_root/vm"
if create_vm_runtime_directory >"$work_root/result" 2>"$work_root/error"; then
  printf 'Accepted a symlinked runtime parent.\n' >&2
  exit 1
fi
printf 'VM runtime parent is unsafe\n  expected directory: %s\n' "$work_root/vm" > "$work_root/expected-error"
cmp "$work_root/expected-error" "$work_root/error"
if remove_vm_runtime_directory "$work_root/other" 2>"$work_root/error"; then
  printf 'Removed a directory outside the isolated runtime.\n' >&2
  exit 1
fi
printf 'Refusing unsafe VM runtime cleanup: %s\n' "$work_root/other" > "$work_root/expected-error"
cmp "$work_root/expected-error" "$work_root/error"

# A disposable service account may not have a login-created runtime root.
fresh_user_directory="$work_root/fresh"
vm_runtime_user_directory() { printf '%s\n' "$fresh_user_directory"; }
sudo() {
  [[ "$1" == install ]] || return 97
  printf '%s\n' "$*" > "$work_root/privileged-command"
  "$@"
}
fresh_runtime=$(create_vm_runtime_directory)
printf 'install -d -m 0700 -o %s -g %s -- %s\n' \
  "$(id -u)" "$(id -g)" "$fresh_user_directory" > "$work_root/expected-command"
cmp "$work_root/expected-command" "$work_root/privileged-command"
[[ "$(stat -c '%a' "$fresh_user_directory")" == 700 ]]
remove_vm_runtime_directory "$fresh_runtime"
unset -f sudo

# Never silently fall back to an unauthorized /tmp path when sockets won't fit.
vm_runtime_user_directory() { printf '%s/too-long\n' "$work_root"; }
if create_vm_runtime_directory >"$work_root/result" 2>"$work_root/error"; then
  printf 'Accepted an overlong runtime socket path.\n' >&2
  exit 1
fi
printf 'VM runtime socket path is too long\n  runtime template: %s/too-long/vm\n  maximum socket path bytes: 107\n' \
  "$work_root" > "$work_root/expected-error"
cmp "$work_root/expected-error" "$work_root/error"
if rg -q 'run_in_launcher|build/bin/' "$SCRIPT_DIR/run-l1-compat.sh"; then
  printf 'L1 compatibility must use PATH commands on the prepared host.\n' >&2
  exit 1
fi
printf 'L1 runtime is private, isolated, and covered by the passt AppArmor policy.\n'

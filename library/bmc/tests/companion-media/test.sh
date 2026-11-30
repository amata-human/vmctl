#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

# Insert an operating-system CD (Cd) and a companion configuration CD (ConfigCd)
# through the BMC's Redfish VirtualMedia, boot the Cd once, and prove that
# firmware connected the companion CD before any operating system starts. The
# Cd holds the UEFI Shell; its startup script lists only the filesystems
# firmware connected and reports whether the companion's marker file is there.

set -euo pipefail

: "${VM_LIBRARY_TEST_VM_BINARY:?VM_LIBRARY_TEST_VM_BINARY is required}"
: "${VM_LIBRARY_TEST_STATE_DIR:?VM_LIBRARY_TEST_STATE_DIR is required}"
: "${VM_LIBRARY_TEST_STACK:?VM_LIBRARY_TEST_STACK is required}"
: "${VM_LIBRARY_TEST_HELPERS:?VM_LIBRARY_TEST_HELPERS is required}"
readonly MEDIA_TIMEOUT_SECONDS=300
readonly CONSOLE_TIMEOUT_SECONDS=900

# shellcheck source=/dev/null
. "$VM_LIBRARY_TEST_HELPERS"

vm() {
  "$VM_LIBRARY_TEST_VM_BINARY" --state-dir "$VM_LIBRARY_TEST_STATE_DIR" "$@"
}

# redfish ACTION runs one Redfish step inside the BMC guest against its local
# endpoint. Actions: insert (both media, then a one-time Cd boot override) and
# restart (ForceRestart).
redfish() {
  local action=$1
  # Public simulator factory credentials of the generic_ami host profile.
  vm shell bmc -- sudo python3 - "$action" <<'PY'
import base64, json, ssl, sys, urllib.request

action = sys.argv[1]
headers = {
    "Authorization": "Basic " + base64.b64encode(b"root:factory_password").decode(),
    "Content-Type": "application/json",
}
context = ssl._create_unverified_context()


def request(path, payload=None, method=None):
    data = None if payload is None else json.dumps(payload).encode()
    req = urllib.request.Request("https://127.0.0.1" + path, data=data, headers=headers, method=method)
    with urllib.request.urlopen(req, context=context, timeout=60) as response:
        body = response.read()
        return json.loads(body) if body else {}


members = request("/redfish/v1/Systems")["Members"]
if len(members) != 1:
    raise SystemExit("expected one Redfish system, found %d" % len(members))
system = members[0]["@odata.id"]

if action == "insert":
    for device, image in (("Cd", "os.img"), ("ConfigCd", "config.img")):
        request(
            system + "/VirtualMedia/" + device + "/Actions/VirtualMedia.InsertMedia",
            {"Image": "http://127.0.0.1:8080/" + image, "Inserted": True, "WriteProtected": True},
        )
        state = request(system + "/VirtualMedia/" + device)
        if state.get("Inserted") is not True:
            raise SystemExit("%s did not report Inserted: %s" % (device, json.dumps(state)))
        print("companion-media: inserted %s from %s" % (device, image))
    request(system, {"Boot": {"BootSourceOverrideEnabled": "Once", "BootSourceOverrideTarget": "Cd"}}, method="PATCH")
    print("companion-media: armed a one-time Cd boot")
elif action == "restart":
    request(system + "/Actions/ComputerSystem.Reset", {"ResetType": "ForceRestart"})
    print("companion-media: requested ForceRestart")
else:
    raise SystemExit("unknown action " + action)
PY
}

# Both media are attached to the target once the BMC adapter has downloaded
# them and the daemon recorded the insertion.
wait_for_inserted_media() {
  local deadline attached
  deadline=$((SECONDS + MEDIA_TIMEOUT_SECONDS))
  while (( SECONDS < deadline )); do
    attached=$(library_test_vm_with_timeout 30 volume ls \
      | awk '$3 == "media" && $6 == "target" { count++ } END { print count + 0 }') || attached=0
    if (( attached == 2 )); then
      printf 'companion-media: both media are attached to the target\n'
      return 0
    fi
    sleep 2
  done
  printf 'The target did not hold both media within %s seconds.\n' "$MEDIA_TIMEOUT_SECONDS" >&2
  library_test_vm_with_timeout 30 volume ls >&2 || true
  return 1
}

# The UEFI Shell prints exactly one verdict line, then powers the target off.
wait_for_companion_verdict() {
  local deadline console
  deadline=$((SECONDS + CONSOLE_TIMEOUT_SECONDS))
  while (( SECONDS < deadline )); do
    console=$(library_test_vm_with_timeout 30 logs target 2>/dev/null) || console=
    if [[ "$console" == *COMPANION-CD-VISIBLE* ]]; then
      printf '%s\n' "$console" | sed -n '/COMPANION-SHELL-STARTED/,/COMPANION-CD-VISIBLE/p'
      return 0
    fi
    if [[ "$console" == *COMPANION-CD-MISSING* ]]; then
      printf 'Firmware did not connect the companion CD during the one-time Cd boot.\n' >&2
      printf '%s\n' "$console" | sed -n '/COMPANION-SHELL-STARTED/,/COMPANION-CD-MISSING/p' >&2
      return 1
    fi
    sleep 5
  done
  printf 'The UEFI Shell reported no companion verdict within %s seconds.\n' \
    "$CONSOLE_TIMEOUT_SECONDS" >&2
  library_test_vm_with_timeout 30 logs target 2>/dev/null | tail -n 60 >&2 || true
  return 1
}

library_test_task 'report companion-media stack status' \
  vm stack ps -f "$VM_LIBRARY_TEST_STACK"
library_test_task 'wait for BMC Redfish service' \
  wait_for_guest_service bmc vm-bmc-mock.service
library_test_task 'wait for companion media server' \
  wait_for_guest_service bmc companion-media-http.service
library_test_task 'insert Cd and ConfigCd and arm a one-time Cd boot' redfish insert
library_test_task 'wait for both media on the target' wait_for_inserted_media
library_test_task 'request Redfish ForceRestart' redfish restart
library_test_task 'wait for the UEFI Shell companion verdict' wait_for_companion_verdict
printf 'bmc-companion-media: firmware connected the ConfigCd companion during a one-time Cd boot.\n'

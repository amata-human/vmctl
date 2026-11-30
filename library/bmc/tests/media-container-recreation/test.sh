#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

# Insert an operating-system CD (Cd) and a configuration CD (ConfigCd) through
# the BMC's Redfish VirtualMedia, recreate the bmc-mock container, and prove the
# virsh shim still knows which medium backs each drive: its block list reports
# each medium at its own drive, and replacing or ejecting ConfigCd leaves the
# Cd medium inserted.

set -euo pipefail

: "${VM_LIBRARY_TEST_VM_BINARY:?VM_LIBRARY_TEST_VM_BINARY is required}"
: "${VM_LIBRARY_TEST_STATE_DIR:?VM_LIBRARY_TEST_STATE_DIR is required}"
: "${VM_LIBRARY_TEST_STACK:?VM_LIBRARY_TEST_STACK is required}"
: "${VM_LIBRARY_TEST_HELPERS:?VM_LIBRARY_TEST_HELPERS is required}"
readonly MEDIA_TIMEOUT_SECONDS=300
readonly CONTAINER_TIMEOUT_SECONDS=300
readonly MEDIA_DIR=/var/lib/recreation-media

# shellcheck source=/dev/null
. "$VM_LIBRARY_TEST_HELPERS"

vm() {
  "$VM_LIBRARY_TEST_VM_BINARY" --state-dir "$VM_LIBRARY_TEST_STATE_DIR" "$@"
}

fail() {
  printf '%s\n' "$1" >&2
  return 1
}

# redfish insert DEVICE IMAGE inserts one served image at a Redfish drive.
redfish() {
  # Public simulator factory credentials of the generic_ami host profile.
  vm shell bmc -- sudo python3 - "$@" <<'PY'
import base64, json, ssl, sys, urllib.request

action, device, image = sys.argv[1:4]
headers = {
    "Authorization": "Basic " + base64.b64encode(b"root:factory_password").decode(),
    "Content-Type": "application/json",
}
context = ssl._create_unverified_context()


def request(path, payload=None):
    data = None if payload is None else json.dumps(payload).encode()
    req = urllib.request.Request("https://127.0.0.1" + path, data=data, headers=headers)
    with urllib.request.urlopen(req, context=context, timeout=120) as response:
        body = response.read()
        return json.loads(body) if body else {}


members = request("/redfish/v1/Systems")["Members"]
if len(members) != 1:
    raise SystemExit("expected one Redfish system, found %d" % len(members))
if action != "insert":
    raise SystemExit("unknown action " + action)
request(
    members[0]["@odata.id"] + "/VirtualMedia/" + device + "/Actions/VirtualMedia.InsertMedia",
    {"Image": "http://127.0.0.1:8080/" + image, "Inserted": True, "WriteProtected": True},
)
print("media-container-recreation: inserted %s from %s" % (device, image))
PY
}

# shim runs the virsh command bmc-mock would run, inside the BMC container.
shim() {
  library_test_vm_with_timeout 120 shell bmc -- sudo podman exec vm-bmc-mock \
    /usr/local/libexec/vm-bmc-virsh --connect vm:///system "$@"
}

digest() {
  library_test_vm_with_timeout 30 shell bmc -- sha256sum "$MEDIA_DIR/$1.img" | awk '{ print $1 }'
}

# attached prints "ID DIGEST" for each medium attached to the target.
attached() {
  library_test_vm_with_timeout 30 volume ls --format json | python3 -I -c '
import json, sys
for volume in json.load(sys.stdin):
    if volume.get("type") == "media" and volume.get("attached_machine_name") == "target":
        print(volume["id"], volume.get("content_sha256", ""))
'
}

media_id() {
  attached | awk -v digest="$1" '$2 == digest { print $1 }'
}

# wait_for_attached DIGEST... waits until the target holds exactly these media.
wait_for_attached() {
  local deadline want got
  want=$(printf '%s\n' "$@" | sort)
  deadline=$((SECONDS + MEDIA_TIMEOUT_SECONDS))
  while (( SECONDS < deadline )); do
    got=$(attached | awk '{ print $2 }' | sort) || got=
    if [[ "$got" == "$want" ]]; then
      printf 'media-container-recreation: the target holds %d expected media\n' "$#"
      return 0
    fi
    sleep 2
  done
  printf 'The target did not hold exactly the expected media within %s seconds.\n' \
    "$MEDIA_TIMEOUT_SECONDS" >&2
  printf 'want:\n%s\ngot:\n%s\n' "$want" "$got" >&2
  return 1
}

container_id() {
  library_test_vm_with_timeout 30 shell bmc -- sudo podman inspect --format '{{.Id}}' vm-bmc-mock 2>/dev/null
}

# Remove the running container; systemd restarts vm-bmc-mock.service, which
# creates a new container from the same image.
recreate_container() {
  local before after deadline
  before=$(container_id) || fail 'The BMC container is not running.'
  library_test_vm_with_timeout 60 shell bmc -- sudo podman rm --force --time 10 vm-bmc-mock >/dev/null
  deadline=$((SECONDS + CONTAINER_TIMEOUT_SECONDS))
  while (( SECONDS < deadline )); do
    after=$(container_id) || after=
    if [[ -n "$after" && "$after" != "$before" ]] \
        && library_test_vm_with_timeout 30 shell bmc -- \
          curl --fail --silent --insecure --output /dev/null https://127.0.0.1/redfish/v1/; then
      printf 'media-container-recreation: replaced container %.12s with %.12s\n' "$before" "$after"
      return 0
    fi
    sleep 2
  done
  fail "The BMC container was not recreated within $CONTAINER_TIMEOUT_SECONDS seconds."
}

# Each drive lists its own medium after the container is recreated.
check_block_list() {
  local listing want
  listing=$(shim domblklist --details power-target)
  want="file cdrom sdb vm-media://$(media_id "$OS_DIGEST")
file cdrom sdc vm-media://$(media_id "$CONFIG_DIGEST")"
  if [[ "$(printf '%s\n' "$listing" | sed 1d | sort)" != "$(printf '%s\n' "$want" | sort)" ]]; then
    printf 'The recreated container lost the media drive mapping.\nwant:\n%s\ngot:\n%s\n' \
      "$want" "$listing" >&2
    return 1
  fi
  printf '%s\n' "$listing"
}

OS_DIGEST=$(digest os)
CONFIG_DIGEST=$(digest config)
REPLACEMENT_DIGEST=$(digest replacement)

library_test_task 'report media-container-recreation stack status' \
  vm stack ps -f "$VM_LIBRARY_TEST_STACK"
library_test_task 'wait for BMC Redfish service' \
  wait_for_guest_service bmc vm-bmc-mock.service
library_test_task 'wait for media server' \
  wait_for_guest_service bmc recreation-media-http.service
library_test_task 'insert the Cd medium' redfish insert Cd os.img
library_test_task 'insert the ConfigCd medium' redfish insert ConfigCd config.img
library_test_task 'wait for both media on the target' \
  wait_for_attached "$OS_DIGEST" "$CONFIG_DIGEST"
library_test_task 'recreate the BMC container' recreate_container
library_test_task 'list each medium at its own drive' check_block_list
library_test_task 'replace the ConfigCd medium' redfish insert ConfigCd replacement.img
library_test_task 'wait for the replacement beside the Cd medium' \
  wait_for_attached "$OS_DIGEST" "$REPLACEMENT_DIGEST"
library_test_task 'eject the ConfigCd medium' \
  shim detach-disk power-target sdc --persistent
library_test_task 'wait for the Cd medium alone' wait_for_attached "$OS_DIGEST"
printf 'bmc-media-container-recreation: media drive mapping survived BMC container recreation.\n'

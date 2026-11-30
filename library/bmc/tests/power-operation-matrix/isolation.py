#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

"""Exercise both BMCs through sessions established before either power request."""

import contextlib
import os
import select
import subprocess
import sys


GUEST_SCRIPT = r'''
query() {
  /usr/local/libexec/vm-bmc-virsh --connect vm:///system power-query power-target
}
printf 'ready\n'
read -rt 90 signal
action=ForceRestart
if [[ "$1" == graceful ]]; then action=GracefulRestart; fi
code=$(curl --silent --show-error --insecure --output /dev/null --write-out '%{http_code}' \
  --user root:redfish --header 'Content-Type: application/json' --request POST \
  --data "{\"ResetType\":\"$action\"}" \
  https://127.0.0.1/redfish/v1/Systems/1/Actions/ComputerSystem.Reset)
[[ "$code" == 204 ]]
deadline=$((SECONDS + 60))
while (( SECONDS < deadline )); do
  operation=$(query)
  if [[ "$1" == graceful && "$operation" == *\"phase\":\"waiting_shutdown\"* ]]; then
    printf 'waiting_shutdown\n'
    read -rt 90 signal
    operation=$(query)
    [[ "$operation" == *\"status\":\"running\"* && "$operation" == *\"phase\":\"waiting_shutdown\"* ]]
    printf 'succeeded\n'
    exit 0
  fi
  if [[ "$1" == forced && "$operation" == *\"status\":\"succeeded\"* ]]; then
    printf 'succeeded\n'
    exit 0
  fi
  case "$operation" in
    *\"status\":\"failed\"*|*\"status\":\"superseded\"*)
      printf '%s\n' "$operation" >&2
      exit 1 ;;
  esac
  sleep 0.1
done
printf 'isolation operation timed out: %s\n' "$operation" >&2
exit 1
'''


@contextlib.contextmanager
def guest_session(bmc, role):
    command = [
        os.environ["VM_LIBRARY_TEST_VM_BINARY"],
        "--state-dir", os.environ["VM_LIBRARY_TEST_STATE_DIR"],
        "shell", bmc, "--", "bash", "-ceu", GUEST_SCRIPT, "bash", role,
    ]
    with subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE) as child:
        try:
            yield child
        finally:
            if child.poll() is None:
                child.terminate()
                try:
                    child.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    print(f"warning: killing stalled isolation session for {bmc}", file=sys.stderr)
                    child.kill()
                    child.wait(timeout=10)


def expect(child, marker):
    if not select.select([child.stdout], [], [], 75)[0]:
        raise RuntimeError(f"isolation session did not report {marker}")
    line = child.stdout.readline().decode().strip()
    if line != marker:
        raise RuntimeError(f"isolation session reported {line!r}; expected {marker!r}")


def signal(child):
    child.stdin.write(b"continue\n")
    child.stdin.flush()


def main():
    if len(sys.argv) != 3:
        raise RuntimeError("expected graceful and forced BMC names")
    # No new host CLI commands may be issued between starting A and proving B
    # succeeded: foreground notifications would preempt the scheduler under test.
    with guest_session(sys.argv[1], "graceful") as first, guest_session(sys.argv[2], "forced") as second:
        expect(first, "ready")
        expect(second, "ready")
        signal(first)
        expect(first, "waiting_shutdown")
        signal(second)
        expect(second, "succeeded")
        signal(first)
        expect(first, "succeeded")
        for child in (first, second):
            if child.wait(timeout=10) != 0:
                raise RuntimeError("isolation guest session failed")


if __name__ == "__main__":
    try:
        main()
    except (OSError, RuntimeError, subprocess.SubprocessError) as error:
        print(f"BMC power isolation failed: {error}", file=sys.stderr)
        sys.exit(1)

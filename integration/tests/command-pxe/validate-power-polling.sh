#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

# Sourced in a subshell by validate.sh with the shared PXE fixture helpers.
# Bring the three-role PXE fixture to the field repro's 21 running machines.
peers_file="$VM_INTEGRATION_STATE_DIR/command-pxe-peers.yaml"
{
  printf 'version: "0.2"\nname: command-pxe-peers\nvms:\n'
  for ((i=1; i<=18; i++)); do
    printf '  poll-peer-%02d:\n    image: integration/command-pxe/target\n    cpus: 1\n    memory_mib: 512\n    wait_ready: false\n' "$i"
    if [[ "$(uname -m)" == aarch64 ]]; then
      printf '    firmware: /usr/share/qemu-efi-aarch64/QEMU_EFI.fd\n'
    fi
  done
} > "$peers_file"
vm stack up -f "$peers_file"
peer_count=$(vm ps --columns name | awk '/^poll-peer-[0-9][0-9] *$/ {n++} END {print n+0}')
[[ "$peer_count" == 18 ]] || { echo "expected 18 running polling peers, found $peer_count" >&2; exit 1; }

bmc_power() {
  vm_with_timeout 45 shell bmc -- /usr/local/bin/vm-bmc-virsh "$@" power-target
}

wait_power_operation() {
  local action=$1 record id result
  record=$(bmc_power power-query)
  id=$(python3 -c 'import json,sys
op=json.load(sys.stdin)["operation"]
if op["action"] != sys.argv[1] or not op["id"]: sys.exit("unexpected operation: "+str(op))
print(op["id"])' "$action" <<< "$record")
  result=$(vm_with_timeout 310 wait target --operation "$id" --timeout 5m)
  python3 -c 'import json,sys
op=json.load(sys.stdin)
if (op["id"],op["status"]) != (sys.argv[1],"succeeded"): sys.exit("power operation failed: "+str(op))' "$id" <<< "$result"
}

poll_dir=$(mktemp -d)
poll_pids=()
stop_pollers() {
  touch "$poll_dir/stop"
  local pid status=0
  for pid in "${poll_pids[@]}"; do
    wait "$pid" || status=1
  done
  rm -rf "$poll_dir"
  return "$status"
}
trap stop_pollers EXIT
poll() {
  local source=$1 period=$2
  while [[ ! -e "$poll_dir/stop" ]]; do
    if [[ "$source" == cli ]]; then
      vm_with_timeout 45 ps --all >/dev/null || return 1
    else
      bmc_power domstate >/dev/null || return 1
    fi
    echo ok >> "$poll_dir/$source"
    sleep "$period"
  done
}
poll cli 2 & poll_pids+=("$!")
poll bmc 5 & poll_pids+=("$!")
for ((i=0; i<50; i++)); do
  [[ -s "$poll_dir/cli" && -s "$poll_dir/bmc" ]] && break
  sleep 1
done
[[ -s "$poll_dir/cli" && -s "$poll_dir/bmc" ]] || { echo 'CLI and BMC polling did not start' >&2; exit 1; }
bmc_power destroy
wait_power_operation ForceOff
[[ "$(bmc_power domstate)" == 'shut off' ]] || { echo 'ForceOff left the target powered on' >&2; exit 1; }
expect_redfish_status 'PXE one-shot override' PATCH "$SYSTEM_URL" \
  '{"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Pxe"}}' 204
cli_before=$(wc -l < "$poll_dir/cli")
bmc_before=$(wc -l < "$poll_dir/bmc")
bmc_power start
wait_power_operation On
# Observe installer traffic from the tower. A target-scoped shell could
# itself recover a stranded boot intent and mask the starvation bug.
deadline=$((SECONDS + 300))
while true; do
  requests=$(installer_request_count)
  (( requests > 0 )) && break
  (( SECONDS < deadline )) || { echo 'no PXE installer request after On' >&2; exit 1; }
  sleep 2
done
for ((i=0; i<50; i++)); do
  (( $(wc -l < "$poll_dir/cli") > cli_before && $(wc -l < "$poll_dir/bmc") > bmc_before )) && break
  sleep 1
done
(( $(wc -l < "$poll_dir/cli") > cli_before && $(wc -l < "$poll_dir/bmc") > bmc_before )) || { echo 'CLI or BMC polling stalled during network boot' >&2; exit 1; }
printf 'command-pxe: installer request observed with %s CLI polls and %s BMC polls completed\n' "$(wc -l < "$poll_dir/cli")" "$(wc -l < "$poll_dir/bmc")"
trap - EXIT
stop_pollers

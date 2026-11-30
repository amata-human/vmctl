#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly INTEGRATION_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
readonly REPOSITORY_DIR="$(cd -- "$INTEGRATION_DIR/.." && pwd)"
readonly LAUNCHER_IMAGE="${VM_INTEGRATION_LAUNCHER_IMAGE:-vm-integration-launcher:dev}"
readonly DEFAULT_INTEGRATION_BASES="debian-13 ubuntu-22.04 ubuntu-24.04 ubuntu-26.04 rocky-10.2"
readonly DEFAULT_ACCEPTANCE_TESTS="project-config simple-pxe command-pxe oci-registry registry-transfer power-control dynamic-network-attachments network-export stack-network-link network-pairing devices"
readonly LIBRARY_AMD64_ROOT_TAG="library/ubuntu-26.04-amd64"
readonly L1_VM_SHELL_MAX_ATTEMPTS=10
readonly L1_VM_SHELL_RETRY_DELAY_SECONDS=2
readonly L1_HOST_SETUP_UNIT=vm-l1-host-setup.service
readonly L1_HOST_SETUP_TIMEOUT_SECONDS=496
declare -Ar ACCEPTANCE_DAEMON_MODES=(
  [command-pxe]=full
  [devices]=command-only
  [dynamic-network-attachments]=command-only
  [network-export]=command-only
  [network-pairing]=command-only
  [oci-registry]=command-only
  [power-control]=full
  [project-config]=command-only
  [registry-transfer]=command-only
  [simple-pxe]=command-only
  [stack-network-link]=command-only
)
# shellcheck source=library-reference.sh
. "$INTEGRATION_DIR/scripts/library-reference.sh"
# shellcheck source=../../library/process-cleanup.sh
. "$REPOSITORY_DIR/library/process-cleanup.sh"

integration_bases() {
  local -a bases
  read -r -a bases \
    <<<"${VM_INTEGRATION_BASES:-$DEFAULT_INTEGRATION_BASES}"
  printf '%s\n' "${bases[@]}"
}

integration_tests() {
  local -a tests
  read -r -a tests \
    <<<"${VM_INTEGRATION_TESTS:-$DEFAULT_ACCEPTANCE_TESTS}"
  printf '%s\n' "${tests[@]}"
}

acceptance_daemon_mode() {
  local configured mode=command-only test
  while IFS= read -r test; do
    if [[ ! "$test" =~ ^[a-z0-9][a-z0-9.-]*$ ]]; then
      printf 'Invalid integration test name: %s\n' "$test" >&2
      return 1
    fi
    configured=${ACCEPTANCE_DAEMON_MODES[$test]-}
    case "$configured" in
      full) mode=full ;;
      command-only) ;;
      "")
        printf 'L0 acceptance daemon mode is not configured: %s\n' "$test" >&2
        return 1
        ;;
      *)
        printf 'Invalid L0 acceptance daemon mode for %s: %s\n' \
          "$test" "$configured" >&2
        return 1
        ;;
    esac
  done < <(integration_tests)
  printf '%s\n' "$mode"
}

acceptance_daemon_mode_tests() {
  printf '%s\n' "${!ACCEPTANCE_DAEMON_MODES[@]}" | sort
}

host_acceleration() {
  if [[ -c /dev/kvm && -r /dev/kvm && -w /dev/kvm ]]; then
    printf 'kvm\n'
    return
  fi
  printf 'tcg\n'
}

retry_vm_shell_on_disconnect() {
  local attempt status
  for ((attempt = 1; attempt <= L1_VM_SHELL_MAX_ATTEMPTS; attempt++)); do
    if "$@"; then
      return 0
    else
      status=$?
    fi
    if [[ "$status" != 255 || "$attempt" == "$L1_VM_SHELL_MAX_ATTEMPTS" ]]; then
      return "$status"
    fi
    printf 'vm shell disconnected with status 255; retrying attempt %d of %d\n' \
      "$((attempt + 1))" "$L1_VM_SHELL_MAX_ATTEMPTS" >&2 || return
    sleep "$L1_VM_SHELL_RETRY_DELAY_SECONDS" || return
  done
}

l1_now_seconds() {
  printf '%d\n' "$SECONDS"
}

stage_l1_vm_binary() {
  if [[ "$#" != 3 ]]; then
    printf 'L1 binary staging requires a vm binary, state directory, and source binary.\n' >&2
    return 1
  fi
  local vm_binary=$1 state_dir=$2 source_binary=$3
  "$vm_binary" --state-dir "$state_dir" shell l1 -- \
    sudo sh -ceu '
      staged=$(mktemp "$1/.vm.XXXXXXXX")
      trap '"'"'rm -f -- "$staged"'"'"' EXIT
      cat >"$staged"
      chmod 0755 "$staged"
      mv -f -- "$staged" "$1/vm"
    ' -- /usr/local/bin <"$source_binary"
}

stage_l1_passt_binary() {
  if [[ "$#" != 3 ]]; then
    printf 'L1 passt staging requires a vm binary, state directory, and artifact directory.\n' >&2
    return 1
  fi
  local vm_binary=$1 state_dir=$2 artifact_directory=$3
  local -a candidates=("$artifact_directory"/passt/*/passt)
  if [[ ${#candidates[@]} != 1 || ! -f "${candidates[0]}" || ! -x "${candidates[0]}" ]]; then
    printf 'Expected one executable prebuilt passt artifact.\n  artifact directory: %s\n' \
      "$artifact_directory" >&2
    return 1
  fi
  local source_binary=${candidates[0]}
  local version
  version=$(basename -- "$(dirname -- "$source_binary")") || return
  if [[ ! "$version" =~ ^[A-Za-z0-9._-]+$ ]]; then
    printf 'Prebuilt passt artifact has an invalid version directory.\n  version: %s\n' \
      "$version" >&2
    return 1
  fi
  printf 'Staging prebuilt passt %s in the L1 host.\n' "$version" || return
  "$vm_binary" --state-dir "$state_dir" shell l1 -- sudo sh -ceu '
    version=$1
    destination="/usr/local/lib/vm/passt/$version"
    install -d -m 0755 "$destination"
    staged=$(mktemp "$destination/.passt.XXXXXXXX")
    trap '\''rm -f -- "$staged"'\'' EXIT
    cat >"$staged"
    chmod 0755 "$staged"
    mv -f -- "$staged" "$destination/passt"
  ' sh "$version" <"$source_binary"
}

# Keep source-build coverage on two clean APT distributions. Other cells still
# exercise the default setup path, including Rocky's manual dependencies.
run_l1_native_setup() {
  local vm_binary=$1 state_dir=$2 base=$3
  case "$base" in
    debian-13|ubuntu-24.04) ;;
    *) return 0 ;;
  esac
  printf 'Installing native QEMU on %s\n' "$base" || return
  run_l1_host_setup "$vm_binary" "$state_dir" \
    /usr/local/bin/vm host setup --apply --user-id 1000 --native-devices || return
  printf 'Verifying native QEMU reuse on %s\n' "$base" || return
  run_l1_host_setup "$vm_binary" "$state_dir" \
    /usr/local/bin/vm host setup --apply --user-id 1000 --native-devices --skip-deps
}

run_l1_host_setup() {
  if [[ "$#" -lt 3 ]]; then
    printf 'L1 host setup requires a vm binary, state directory, and command.\n' >&2
    return 1
  fi
  local vm_binary=$1 state_dir=$2 started_at deadline argument
  local timeout_seconds=$L1_HOST_SETUP_TIMEOUT_SECONDS
  shift 2
  for argument in "$@"; do
    if [[ "$argument" == --native-devices ]]; then
      # Source compilation can be slow on TCG-only L1 runners.
      timeout_seconds=5400
    fi
  done
  started_at=$(l1_now_seconds) || return
  deadline=$((started_at + timeout_seconds))
  local -a shell_command=(
    "$vm_binary" --state-dir "$state_dir" shell l1 --
  )
  local journal_tail_pid=
  stop_journal_tail() {
    if [[ -n "$journal_tail_pid" ]]; then
      if kill "$journal_tail_pid" 2>/dev/null; then
        :
      fi
      if wait "$journal_tail_pid" 2>/dev/null; then
        :
      fi
      journal_tail_pid=
    fi
  }
  local start_status=0
  if "${shell_command[@]}" sudo systemd-run \
      --quiet \
      --unit="$L1_HOST_SETUP_UNIT" \
      --property=Type=oneshot \
      --property=RemainAfterExit=yes \
      -- "$@"; then
    :
  else
    start_status=$?
    if [[ "$start_status" == 255 ]]; then
      printf 'vm shell disconnected while starting L1 host setup; observing %s without replaying the command\n' \
        "$L1_HOST_SETUP_UNIT" >&2 || return
    else
      printf 'L1 host setup start returned status %d; observing %s without replaying the command\n' \
        "$start_status" "$L1_HOST_SETUP_UNIT" >&2 || return
    fi
  fi

  # Stream setup output into the CI job log while observing the unit. Include
  # existing entries because the unit can start before systemd-run returns.
  "${shell_command[@]}" sudo journalctl \
    --quiet --no-pager --output=cat --lines=all --follow \
    --unit="$L1_HOST_SETUP_UNIT" &
  journal_tail_pid=$!

  local observation status load_state active_state sub_state result main_status
  local field value attempt=0 now
  while true; do
    attempt=$((attempt + 1))
    if observation=$("${shell_command[@]}" sudo systemctl show \
          --property=LoadState \
          --property=ActiveState \
          --property=SubState \
          --property=Result \
          --property=ExecMainStatus \
          "$L1_HOST_SETUP_UNIT"); then
      :
    else
      status=$?
      if [[ "$status" == 255 ]]; then
        if ! now=$(l1_now_seconds); then
          stop_journal_tail
          return 1
        fi
        if ((now >= deadline)); then
          stop_journal_tail
          printf 'L1 host setup did not finish within %d seconds.\n' \
            "$timeout_seconds" >&2
          printf '  unit: %s\n' "$L1_HOST_SETUP_UNIT" >&2
          return 124
        fi
        if ! printf 'vm shell disconnected with status 255 while observing L1 host setup; retrying attempt %d before the %d-second deadline\n' \
            "$((attempt + 1))" "$timeout_seconds" >&2; then
          stop_journal_tail
          return 1
        fi
        if ! sleep "$L1_VM_SHELL_RETRY_DELAY_SECONDS"; then
          stop_journal_tail
          return 1
        fi
        continue
      fi
      stop_journal_tail
      printf 'L1 host setup state could not be observed for %s (status %d).\n' \
        "$L1_HOST_SETUP_UNIT" "$status" >&2
      return "$status"
    fi

    load_state=
    active_state=
    sub_state=
    result=
    main_status=
    while IFS='=' read -r field value; do
      case "$field" in
        LoadState) load_state=$value ;;
        ActiveState) active_state=$value ;;
        SubState) sub_state=$value ;;
        Result) result=$value ;;
        ExecMainStatus) main_status=$value ;;
      esac
    done <<<"$observation"

    if [[ "$load_state" != loaded ]]; then
      stop_journal_tail
      printf 'L1 host setup unit is unavailable after its single start attempt.\n' >&2
      printf '  unit: %s\n  load state: %s\n' \
        "$L1_HOST_SETUP_UNIT" "${load_state:-unknown}" >&2
      if [[ "$start_status" != 0 ]]; then
        return "$start_status"
      fi
      return 1
    fi
    if [[ "$active_state" == active && "$sub_state" == exited \
        && "$result" == success && "$main_status" == 0 ]]; then
      stop_journal_tail
      "${shell_command[@]}" sudo systemctl stop "$L1_HOST_SETUP_UNIT"
      return
    fi
    if [[ "$active_state" == failed || "$result" != success \
        && -n "$result" ]]; then
      stop_journal_tail
      printf 'L1 host setup unit failed.\n' >&2
      printf '  unit: %s\n  active state: %s\n  substate: %s\n  result: %s\n  exit status: %s\n' \
        "$L1_HOST_SETUP_UNIT" "${active_state:-unknown}" \
        "${sub_state:-unknown}" "${result:-unknown}" \
        "${main_status:-unknown}" >&2
      "${shell_command[@]}" sudo journalctl \
        --quiet --no-pager --output=cat --unit="$L1_HOST_SETUP_UNIT" -n 200 >&2 || {
          status=$?
          printf 'warning: L1 host setup journal could not be read (status %d).\n' \
            "$status" >&2
        }
      "${shell_command[@]}" sudo systemctl reset-failed \
        "$L1_HOST_SETUP_UNIT" >/dev/null 2>&1 || {
          status=$?
          printf 'warning: L1 host setup unit could not be reset (status %d).\n' \
            "$status" >&2
        }
      return 1
    fi
    if [[ "$active_state" == activating \
        || "$active_state" == active && "$sub_state" == running ]]; then
      if ! now=$(l1_now_seconds); then
        stop_journal_tail
        return 1
      fi
      if ((now >= deadline)); then
        stop_journal_tail
        printf 'L1 host setup did not finish within %d seconds.\n' \
          "$timeout_seconds" >&2
        printf '  unit: %s\n' "$L1_HOST_SETUP_UNIT" >&2
        return 124
      fi
      if ! sleep "$L1_VM_SHELL_RETRY_DELAY_SECONDS"; then
        stop_journal_tail
        return 1
      fi
      continue
    fi
    stop_journal_tail
    printf 'L1 host setup unit entered an unexpected state.\n' >&2
    printf '  unit: %s\n  active state: %s\n  substate: %s\n  result: %s\n  exit status: %s\n' \
      "$L1_HOST_SETUP_UNIT" "${active_state:-unknown}" \
      "${sub_state:-unknown}" "${result:-unknown}" \
      "${main_status:-unknown}" >&2
    return 1
  done
}

acceptance_require_kvm() {
  case "${VM_INTEGRATION_REQUIRE_KVM:-false}" in
    true) printf 'true\n' ;;
    false) printf 'false\n' ;;
    *)
      printf 'Invalid L0 require_kvm value: %s\n' \
        "$VM_INTEGRATION_REQUIRE_KVM" >&2
      return 1
      ;;
  esac
}

acceptance_should_skip_for_kvm() {
  local require_kvm=$1 acceleration=$2
  [[ "$require_kvm" == true && "$acceleration" != kvm ]]
}

acceptance_test_definitions() {
  local definition
  for definition in "$INTEGRATION_DIR"/tests/*; do
    [[ -d "$definition" ]] || continue
    [[ ! -f "$definition/l1-topology" ]] || continue
    basename "$definition"
  done | sort
}

integration_test_definitions() {
  local definition
  for definition in "$INTEGRATION_DIR"/tests/*; do
    [[ -d "$definition" ]] || continue
    basename "$definition"
  done | sort
}

validate_run_id() {
  local run_id=$1
  if [[ ! "$run_id" =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$ ]]; then
    printf 'Invalid integration run ID: %s\n' "$run_id" >&2
    return 1
  fi
}

test_runs_in_launcher() {
  [[ -f "$INTEGRATION_DIR/tests/$1/l1-topology" ]]
}

require_file() {
  local path=$1
  if [[ ! -f "$path" ]]; then
    printf 'Required file is missing: %s\n' "$path" >&2
    return 1
  fi
}

require_directory() {
  local path=$1
  if [[ ! -d "$path" ]]; then
    printf 'Required directory is missing: %s\n' "$path" >&2
    return 1
  fi
}

require_command() {
  local name=$1
  if ! command -v "$name" >/dev/null 2>&1; then
    printf 'Required command is unavailable: %s\n' "$name" >&2
    return 1
  fi
}

validate_test_definition() {
  local test=$1
  [[ "$test" =~ ^[a-z0-9][a-z0-9.-]*$ ]] || {
    printf 'Invalid integration test name: %s\n' "$test" >&2
    return 1
  }
  require_directory "$INTEGRATION_DIR/tests/$test"
  require_file "$INTEGRATION_DIR/tests/$test/vm.yaml"
  require_file "$INTEGRATION_DIR/tests/$test/setup.sh"
  require_file "$INTEGRATION_DIR/tests/$test/validate.sh"
  require_file "$INTEGRATION_DIR/tests/$test/destroy.sh"
}

validate_base_selection() {
  local base
  local -a bases
  mapfile -t bases < <(integration_bases)
  for base in "${bases[@]}"; do
    [[ "$base" =~ ^[a-z0-9][a-z0-9.-]*$ ]] || { printf 'Invalid integration base name: %s\n' "$base" >&2; return 1; }
    require_directory "$INTEGRATION_DIR/roots/$base"
    require_file "$INTEGRATION_DIR/roots/$base/Image.pkr.hcl"
    require_directory "$INTEGRATION_DIR/bases/$base"
    require_file "$INTEGRATION_DIR/bases/$base/Image.pkr.hcl"
    require_file "$INTEGRATION_DIR/bases/$base/vm.yaml"
  done
}

validate_acceptance_selection() {
  local test
  local -a tests
  mapfile -t tests < <(integration_tests)
  for test in "${tests[@]}"; do
    validate_test_definition "$test"
    if test_runs_in_launcher "$test"; then
      printf 'Integration test is not a direct-host acceptance case: %s\n' "$test" >&2
      return 1
    fi
  done
}

docker_config_directory() {
  if [[ -n "${DOCKER_CONFIG:-}" ]]; then
    printf '%s\n' "$DOCKER_CONFIG"
    return
  fi
  printf '%s/.docker\n' "${HOME:?HOME is not set}"
}

container_arguments() {
  local docker_config kvm_group vsock_group
  docker_config=$(docker_config_directory)
  printf '%s\0' run --rm --privileged --security-opt apparmor=unconfined
  if [[ -e /dev/kvm ]]; then
    kvm_group=$(stat -c '%g' /dev/kvm)
    printf '%s\0' --group-add "$kvm_group"
  fi
  if [[ -e /dev/vhost-vsock ]]; then
    vsock_group=$(stat -c '%g' /dev/vhost-vsock)
    if [[ "${vsock_group:-}" != "${kvm_group:-}" ]]; then
      printf '%s\0' --group-add "$vsock_group"
    fi
  fi
  printf '%s\0' \
    --env VM_INTEGRATION_CONTAINER=1 \
    --env NVCR_REPOSITORY="${NVCR_REPOSITORY:-}" \
    --env VM_INTEGRATION_TAG="${VM_INTEGRATION_TAG:-}" \
    --env VM_INTEGRATION_LIBRARY_TAG="${VM_INTEGRATION_LIBRARY_TAG:-}" \
    --env VM_INTEGRATION_LIBRARY_DIGESTS_FILE="${VM_INTEGRATION_LIBRARY_DIGESTS_FILE:-}" \
    --env VM_INTEGRATION_LIBRARY_ROOT_DIGEST="${VM_INTEGRATION_LIBRARY_ROOT_DIGEST:-}" \
    --env VM_INTEGRATION_BASES="${VM_INTEGRATION_BASES:-}" \
    --env VM_INTEGRATION_USE_LOCAL="${VM_INTEGRATION_USE_LOCAL:-}" \
    --env VM_INTEGRATION_KEEP_FAILED="${VM_INTEGRATION_KEEP_FAILED:-}" \
    --env VM_INTEGRATION_PACKER_LOG="${VM_INTEGRATION_PACKER_LOG:-}" \
    --env VM_INTEGRATION_PUSH_REPLACE="${VM_INTEGRATION_PUSH_REPLACE:-}" \
    --env VM_INTEGRATION_RUN_ID="${VM_INTEGRATION_RUN_ID:-}" \
    --env VM_INTEGRATION_SOURCE_REVISION="${VM_INTEGRATION_SOURCE_REVISION:-${GITHUB_SHA:-unknown}}" \
    --volume "$REPOSITORY_DIR:$REPOSITORY_DIR" \
    --volume "$INTEGRATION_DIR/.work/cache/packer:/home/runner/.cache/packer" \
    --volume "$INTEGRATION_DIR/.work/cache/packer-config:/home/runner/.config/packer" \
    --workdir "$REPOSITORY_DIR"
  if [[ -d "$docker_config" ]]; then
    printf '%s\0' --volume "$docker_config:/home/runner/.docker:ro"
  fi
  printf '%s\0' "$LAUNCHER_IMAGE"
}

run_in_launcher() {
  local -a arguments=()
  install -d -m 0700 \
    "$INTEGRATION_DIR/.work/cache/packer" \
    "$INTEGRATION_DIR/.work/cache/packer-config"
  while IFS= read -r -d '' argument; do
    arguments+=("$argument")
  done < <(container_arguments)
  exec docker "${arguments[@]}" "$@"
}

# The test daemon and its directly launched transports need no user manager.
prepare_l1_runtime() {
  local config_root=$1
  install -d -m 0700 "$config_root" || return
  L1_RUNTIME_DIR=$(create_vm_runtime_directory) || return
  export XDG_RUNTIME_DIR="$L1_RUNTIME_DIR"
  export XDG_CONFIG_HOME="$config_root"
}

start_vm_daemon() {
  local vm_binary=$1 log_path=$2 mode=${3:-command-only}
  local -a arguments=(daemon)
  case "$mode" in
    full) ;;
    command-only) arguments+=(--command-only) ;;
    *)
      printf 'Invalid VM daemon mode: %s\n' "$mode" >&2
      return 1
      ;;
  esac
  install -d -m 0700 "$XDG_RUNTIME_DIR"
  "$vm_binary" "${arguments[@]}" >"$log_path" 2>&1 &
  VM_INTEGRATION_DAEMON_PID=$!
  export VM_INTEGRATION_DAEMON_PID
  local socket_path="$XDG_RUNTIME_DIR/vm/daemon.sock"
  for _ in $(seq 1 100); do
    if [[ -S "$socket_path" ]]; then
      return
    fi
    if ! kill -0 "$VM_INTEGRATION_DAEMON_PID" 2>/dev/null; then
      printf 'vm daemon exited before creating %s\n' "$socket_path" >&2
      sed -n '1,200p' "$log_path" >&2
      return 1
    fi
    sleep 0.1
  done
  printf 'vm daemon did not create %s\n' "$socket_path" >&2
  return 1
}

# Keep acceptance runtimes within the managed passt AppArmor allow-list.
vm_runtime_user_directory() {
  printf '/run/user/%s\n' "$(id -u)"
}

validate_vm_runtime_parent() {
  local directory=$1 metadata
  if [[ ! -d "$directory" || -L "$directory" ]]; then
    printf 'VM runtime parent is unsafe\n  expected directory: %s\n' "$directory" >&2
    return 1
  fi
  metadata=$(stat -c '%u:%a' -- "$directory") || return
  if [[ "$metadata" != "$(id -u):700" ]]; then
    printf 'VM runtime parent is unsafe\n  expected directory: %s\n  expected ownership and mode: %s:700\n  actual ownership and mode: %s\n' \
      "$directory" "$(id -u)" "$metadata" >&2
    return 1
  fi
}

create_vm_runtime_directory() {
  local LC_ALL=C user_directory runtime_parent template random_length
  user_directory=$(vm_runtime_user_directory) || return
  runtime_parent="$user_directory/vm"
  # Account for the longest per-machine socket, not just daemon.sock.
  local socket_suffix='/vm/00000000-0000-0000-0000-000000000000/0000000000000000000000/guest-agent.sock'
  random_length=$((107 - ${#runtime_parent} - 1 - ${#socket_suffix}))
  if ((random_length > 8)); then random_length=8; fi
  if ((random_length < 3)); then
    printf 'VM runtime socket path is too long\n  runtime template: %s\n  maximum socket path bytes: 107\n' "$runtime_parent" >&2
    return 1
  fi
  printf -v template '%*s' "$random_length" ''
  template="$runtime_parent/${template// /X}"
  # Service accounts on disposable runners may have no login session.
  if [[ ! -e "$user_directory" && ! -L "$user_directory" ]]; then
    sudo install -d -m 0700 -o "$(id -u)" -g "$(id -g)" -- "$user_directory" || return
  fi
  validate_vm_runtime_parent "$user_directory" || return
  if [[ ! -e "$runtime_parent" && ! -L "$runtime_parent" ]]; then
    mkdir -p -m 0700 -- "$runtime_parent" || return
  fi
  validate_vm_runtime_parent "$runtime_parent" || return
  mktemp -d "$template"
}

remove_vm_runtime_directory() {
  local runtime_directory=$1 user_directory
  user_directory=$(vm_runtime_user_directory) || return
  if [[ ! "$runtime_directory" =~ ^"$user_directory/vm/"[A-Za-z0-9]{3,8}$ \
      || -L "$runtime_directory" ]]; then
    printf 'Refusing unsafe VM runtime cleanup: %s\n' "$runtime_directory" >&2
    return 1
  fi
  rm -rf -- "$runtime_directory"
}

# Save only process logs, never runtime identity files or guest configuration.
capture_vm_runtime_diagnostics() (
  set -euo pipefail
  umask 077
  local destination=$1 daemon_log=$2 runtime_directory=$3
  install -d -m 0700 "$destination" || return
  if [[ -f "$daemon_log" ]]; then
    install -m 0600 "$daemon_log" "$destination/vm-daemon.log" || return
  fi
  if [[ -d "$runtime_directory" ]]; then
    find "$runtime_directory" -type f \
      \( -name passt.log -o -name qemu.log \) -printf '%P\0' > "$destination/runtime-log-files" || return
    tar -C "$runtime_directory" --null -T "$destination/runtime-log-files" \
      -cf "$destination/runtime-logs.tar" || return
    rm -- "$destination/runtime-log-files" || return
  fi
)

stop_vm_daemon() {
  local timeout_seconds=${1:-10}
  local pid=${VM_INTEGRATION_DAEMON_PID:-}
  [[ -n "$pid" ]] || return 0
  if ! stop_library_test_process "$pid" 'VM integration daemon' "$timeout_seconds"; then
    return 1
  fi
  VM_INTEGRATION_DAEMON_PID=
  export VM_INTEGRATION_DAEMON_PID
}

ensure_vm_identity() {
  local state_dir=$1 identity_dir="$1/ssh"
  if [[ -f "$identity_dir/identity" && -f "$identity_dir/identity.pub" ]]; then
    return
  fi
  if [[ -e "$identity_dir/identity" || -e "$identity_dir/identity.pub" ]]; then
    printf 'Managed SSH identity is incomplete in %s\n' "$identity_dir" >&2
    return 1
  fi
  install -d -m 0700 "$identity_dir"
  ssh-keygen -q -t ed25519 -N '' -C vm-managed -f "$identity_dir/identity"
  chmod 0600 "$identity_dir/identity"
  chmod 0644 "$identity_dir/identity.pub"
}

local_l1_tag() {
  printf 'integration/l1-%s\n' "$1"
}

local_root_tag() {
  printf 'integration/root-%s\n' "$1"
}

base_version() {
  printf '%s\n' "${1#*-}"
}

remote_l1_reference() {
  local base=$1
  : "${NVCR_REPOSITORY:?NVCR_REPOSITORY must name the NVCR repository}"
  : "${VM_INTEGRATION_TAG:?VM_INTEGRATION_TAG must name an image tag}"
  printf '%s/%s:%s\n' "${NVCR_REPOSITORY%/}" "$base" "$VM_INTEGRATION_TAG"
}

library_amd64_root_reference() {
  local digest=${VM_INTEGRATION_LIBRARY_ROOT_DIGEST:-} repository
  if [[ ! "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
    printf 'Invalid reusable-library AMD64 root manifest digest: %s\n' "$digest" >&2
    printf '  hint: use the digest emitted when the library root was published\n' >&2
    return 1
  fi
  repository=$(remote_library_repository "$LIBRARY_AMD64_ROOT_TAG") || return
  printf '%s@%s\n' "$repository" "$digest"
}

pull_amd64_library_root() {
  local vm_binary=$1 state_dir=$2 reference
  reference=$(library_amd64_root_reference) || return
  "$vm_binary" --state-dir "$state_dir" image pull \
    --tag "$LIBRARY_AMD64_ROOT_TAG" "$reference"
}

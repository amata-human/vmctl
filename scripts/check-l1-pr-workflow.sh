#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail
readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
python3 - "$SCRIPT_DIR/../.github/workflows/l1-acceptance.yml" <<'PY'
import os
import subprocess
import sys
import tempfile
import textwrap
from pathlib import Path
workflow = Path(sys.argv[1]).read_text()
required_ci = (Path(sys.argv[1]).parent / 'ci.yml').read_text()
assert '  pull_request:\n' in required_ci
assert '  merge_group:\n' in required_ci
assert '  push:\n    branches:\n      - main\n' in required_ci
assert 'on:\n  push:\n    branches:\n      - main\n\npermissions:' in workflow
for trigger in ('pull_request', 'merge_group', 'workflow_call', 'workflow_dispatch', 'schedule'):
    assert f'  {trigger}:\n' not in workflow
assert 'l1-host-checks' not in required_ci
assert 'l1-acceptance.yml' not in required_ci
matrix = workflow.split('  l1-compatibility:\n', 1)[1]
assert '    runs-on:\n      group: nv-cpu-general\n      labels: linux-amd64-cpu16\n' in matrix
assert '    runs-on: ubuntu-latest\n' not in matrix
assert '    needs:\n      - l1-image-build\n' in matrix
assert '      fail-fast: false\n' in matrix
assert 'VM_INTEGRATION_USE_LOCAL' not in matrix
assert 'Build the L1 image under review' not in matrix
assert "      - name: Build native QEMU and passt in matching Docker image\n" in matrix
assert 'build_mode=passt-only' in matrix
assert "      - name: Verify native QEMU host setup under TCG\n        if: matrix.base != 'debian-13'\n" in matrix
assert 'scripts/build-native-qemu-container.sh "$VM_INTEGRATION_BASES" "$artifact_directory" "$build_mode"' in matrix
assert 'integration/scripts/test-native-qemu-vm.sh "$VM_INTEGRATION_BASES" "$artifact_directory"' in matrix
assert 'VM_INTEGRATION_PULL_REMOTE: "1"' in matrix

assert 'go clean -cache' not in matrix
run_l1 = (Path(sys.argv[1]).parents[2] / 'integration' / 'scripts' / 'run-l1-compat.sh').read_text()
assert '"$VM_BINARY" doctor' in run_l1
assert 'require_command passt' not in run_l1
runtime_library = (Path(sys.argv[1]).parents[2] / 'integration' / 'scripts' / 'lib.sh').read_text()
assert 'require_command passt' not in runtime_library

# Diagnose the same runner at each boundary, including failed L1 runs.
diagnostic_steps = ('Analyze storage before setup', 'Install Go',
                    'Prepare VM environment', 'Install compatibility result helper',
                    'Analyze storage after setup', 'Validate runner hardware',
                    'Run L1 host compatibility', 'Analyze storage after L1',
                    'Remove per-run state')
positions = [matrix.index(f'      - name: {name}\n') for name in diagnostic_steps]
assert positions == sorted(positions), positions
assert '      - name: Analyze storage after L1\n        if: always()\n' in matrix
analyzer = Path(sys.argv[1]).parents[2] / 'scripts/analyze-l1-storage.sh'
# Mock the bounded probes: exercise both successful and unavailable tools,
# without scanning the development host or contacting Docker.
for status in (0, 124, 127):
    result = subprocess.run(['bash', '-c',
        'timeout() { printf "probe %s\\n" "$*"; return "$PROBE_STATUS"; }; '
        'export -f timeout; bash "$1" fixture', 'test', str(analyzer)],
        env=dict(os.environ, GITHUB_WORKSPACE='/tmp', RUNNER_TEMP='/tmp',
                 PROBE_STATUS=str(status)), capture_output=True, text=True)
    assert result.returncode == 0, result
    assert 'probe 30s df -hT' in result.stdout, result.stdout
    assert 'probe 30s sudo -n du -x -B1 --max-depth=1 -- /usr' in result.stdout
    assert 'probe 30s docker system df' in result.stdout
    assert result.stdout.endswith('::endgroup::\n'), result.stdout
    assert ('Storage probe incomplete' in result.stderr) == bool(status), result.stderr

# Execute the actual storage check with separate workspace and temporary
# filesystems. Images and VM state are stored under integration, not RUNNER_TEMP.
hardware = matrix.split('      - name: Validate runner hardware\n', 1)[1]
storage = '          storage_bytes=' + hardware.split('          storage_bytes=', 1)[1]
storage = textwrap.dedent(storage.split('          command -v docker', 1)[0])
df_mock = '''df() {
  if [[ "${*: -1}" == "$GITHUB_WORKSPACE/integration" ]]; then
    available=$WORKSPACE_BYTES
  elif [[ "${*: -1}" == "$RUNNER_TEMP" ]]; then
    available=$TEMP_BYTES
  else
    printf 'unexpected storage path: %s\\n' "${*: -1}" >&2
    return 2
  fi
  printf 'Filesystem 1B-blocks Used Available Use%% Mounted\\n'
  printf 'fixture 99999999999 0 %s 0%% /fixture\\n' "$available"
}
'''
minimum = 10 * 1024**3
for label, workspace, temporary, expected in (
    ('small runner temp', 20 * 1024**3, 10483798016, 0),
    ('full workspace', minimum - 1, 20 * 1024**3, 1),
    ('exact minimum', minimum, 0, 0),
    ('invalid measurement', 'unknown', 20 * 1024**3, 1),
):
    result = subprocess.run(['bash', '-euo', 'pipefail', '-c', df_mock + storage],
                            env=dict(os.environ, GITHUB_WORKSPACE='/checkout',
                                     RUNNER_TEMP='/runner-temp', WORKSPACE_BYTES=str(workspace),
                                     TEMP_BYTES=str(temporary)), capture_output=True, text=True)
    assert result.returncode == expected, (label, result)
    if expected:
        assert result.stderr == (
            f'L1 compatibility requires 10 GiB available storage at /checkout/integration; observed {workspace} bytes.\n'
        ), (label, result.stderr)

for base in ('debian-13', 'ubuntu-22.04', 'ubuntu-24.04', 'ubuntu-26.04', 'rocky-10.2'):
    assert f'          - {base}\n' in matrix
    stack = (Path(sys.argv[1]).parents[2] / 'integration' / 'bases' / base / 'vm.yaml').read_text()
    assert '    cpus: 2\n' in stack
    assert '    memory_mib: 4096\n' in stack
assert '  group: l1-host-compatibility-${{ github.ref }}\n' in workflow
assert '  cancel-in-progress: false\n' in workflow
step = workflow.split('      - name: Detect changed image inputs\n', 1)[1]
block = step.split('        run: |\n', 1)[1].split('\n      - name:', 1)[0]
script = '\n'.join(line[10:] for line in block.splitlines())
# Simulate changed paths; this never invokes Git or changes a checkout.
preamble = r'''git() {
  printf '%s\n' "$*" >> "$DIFF_TRACE"
  [[ "${DIFF_ERROR:-0}" == 0 ]] || return "$DIFF_ERROR"
  while [[ "$#" != 0 && "$1" != -- ]]; do shift; done
  [[ "$#" != 0 ]] || return 2
  shift
  local requested changed
  for requested in "$@"; do
    for changed in ${CHANGED_PATHS:-}; do
      case "$changed" in
        "$requested"|"$requested"/*) return 1 ;;
      esac
    done
  done
  return 0
}
'''
cases = [
    ('pull request', 'pull_request', 'refs/pull/257/merge', '', '', False, '', False),
    ('merge queue', 'merge_group', 'refs/heads/gh-readonly-queue/main/test', '', '', False, '', False),
    ('branch push', 'push', 'refs/heads/fix/test', 'before', 'integration/bases/rocky-10.2/provision.sh', False, '', False),
    ('new branch push', 'push', 'refs/heads/fix/new', '000000', 'integration/bases/rocky-10.2/provision.sh', False, '', False),
    ('workflow-only main push', 'push', 'refs/heads/main', 'before', '.github/workflows/l1-acceptance.yml', False, '', True),
    ('one base changed', 'push', 'refs/heads/main', 'before', 'integration/bases/rocky-10.2/provision.sh', True, 'rocky-10.2', True),
    ('global build input changed', 'push', 'refs/heads/main', 'before', 'integration/Dockerfile', True, 'debian-13 ubuntu-22.04 ubuntu-24.04 ubuntu-26.04 rocky-10.2', True),
    ('main unchanged', 'push', 'refs/heads/main', 'before', '', False, '', True),
    ('new main', 'push', 'refs/heads/main', '000000', '', True, 'debian-13 ubuntu-22.04 ubuntu-24.04 ubuntu-26.04 rocky-10.2', False),
    ('manual branch', 'workflow_dispatch', 'refs/heads/fix/test', '', '', False, '', False),
    ('manual main', 'workflow_dispatch', 'refs/heads/main', '', '', False, '', False),
    ('scheduled', 'schedule', 'refs/heads/main', '', '', False, '', False),
]
with tempfile.TemporaryDirectory() as directory:
    for label, event, ref, before, changed_paths, rebuild, bases, called in cases:
        output = Path(directory) / 'output'
        trace = Path(directory) / 'trace'
        output.write_text('')
        trace.write_text('')
        env = dict(os.environ, EVENT_NAME=event, GITHUB_REF=ref, BEFORE_SHA=before,
                   GITHUB_SHA='after', GITHUB_OUTPUT=str(output), DIFF_TRACE=str(trace),
                   CHANGED_PATHS=changed_paths)
        subprocess.run(['bash', '-c', preamble + script], env=env, check=True)
        assert output.read_text() == f'rebuild={str(rebuild).lower()}\nbases={bases}\n', label
        assert bool(trace.read_text()) == called, label
gate = required_ci.split('  host-safe-and-static-checks:\n', 1)[1]
assert '    name: Host-safe and static checks\n' in gate
assert '    runs-on: ubuntu-latest\n' in gate
assert '    if: always()\n' in gate
assert '    needs:\n      - parallel-checks\n' in gate
assert 'PARALLEL_CHECKS_RESULT: ${{ needs.parallel-checks.result }}' in gate
assert 'L1_CHECKS_RESULT' not in gate
gate_script = '\n'.join(line[10:] for line in gate.split('        run: |\n', 1)[1].splitlines())
for parallel_result in ('success', 'failure', 'cancelled', 'skipped'):
    result = subprocess.run(['bash', '-euo', 'pipefail', '-c', gate_script],
                            env=dict(os.environ, PARALLEL_CHECKS_RESULT=parallel_result),
                            capture_output=True, text=True)
    successful = parallel_result == 'success'
    assert result.returncode == (0 if successful else 1), (parallel_result, result)
    expected = '' if successful else (
        'One or more required checks did not complete successfully\n'
        f'  parallel checks result: {parallel_result}\n'
        '  hint: inspect failed or skipped checks before merging\n')
    assert result.stderr == expected, (parallel_result, result.stderr)
    assert result.stdout == '', result.stdout
print('Required CI gates PRs and merge queues on ordinary checks; L1 runs only on main pushes on NVIDIA runners.')
PY

# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]

class RuntimeTests(unittest.TestCase):
    def launch(self, missing=False, overrides=''):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / 'etc/vm').mkdir(parents=True)
            defaults = (ROOT / 'defaults.env').read_text() + '\nBMC_MOCK_IMAGE=localhost/vm-library/bmc-mock:test\n'
            (root / 'etc/vm/bmc-defaults').write_text(defaults)
            (root / 'etc/vm/environment').write_text(overrides)
            podman = root / 'podman'
            podman.write_text('#!/bin/sh\nprintf "%s\\n" "$*" >>"$CALL_LOG"\nif [ "$1 $2" = "image exists" ]; then exit "$MISSING"; fi\n')
            podman.chmod(0o755)
            script = (ROOT / 'run-bmc-mock.sh').read_text().replace('/etc/', str(root) + '/etc/').replace('/var/lib/vm-bmc-mock', str(root) + '/state')
            result = subprocess.run(['sh', '-c', script], text=True, capture_output=True,
                env={**os.environ, 'PATH': str(root) + ':' + os.environ['PATH'],
                     'CALL_LOG': str(root / 'calls'), 'MISSING': '1' if missing else '0'})
            calls = (root / 'calls').read_text().splitlines() if (root / 'calls').exists() else []
            return result, calls

    def test_standalone_defaults_run_without_download(self):
        result, calls = self.launch()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(calls[-1].startswith('run --pull=never '))
        self.assertIn('--machine-role host', calls[-1])
        self.assertIn('--hardware-profile generic_ami', calls[-1])
        self.assertIn('--state-backend libvirt', calls[-1])
        self.assertNotIn('--dpu-bmc-firmware', calls[-1])
        self.assertFalse(any(c.startswith('pull ') for c in calls))

    def test_missing_image_never_pulls_or_starts(self):
        result, calls = self.launch(missing=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('rebuild with the required container', result.stderr)
        self.assertEqual(len(calls), 1)

    def test_deployment_overrides_defaults(self):
        result, calls = self.launch(overrides='BMC_MACHINE_ROLE=dpu\nBMC_INSTANCE_INDEX=7\nBMC_DPU_COUNT=1\nBMC_DPU_INDEX=2\nBMC_MOCK_IMAGE=localhost/custom/bmc:preloaded\n')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('--machine-role dpu', calls[-1])
        self.assertIn('--instance-index 7', calls[-1])
        self.assertIn('--dpu-index 2', calls[-1])
        self.assertIn('--dpu-bmc-firmware mock-bmc', calls[-1])
        self.assertIn('localhost/custom/bmc:preloaded', calls[-1])

    def test_graceful_restart_escalation_is_passed_only_when_set(self):
        result, calls = self.launch()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn('VM_BMC_GRACEFUL_RESTART_FORCE_AFTER', calls[-1])
        result, calls = self.launch(overrides='VM_BMC_GRACEFUL_RESTART_FORCE_AFTER=5m\n')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('--env VM_BMC_GRACEFUL_RESTART_FORCE_AFTER=5m localhost/vm-library/bmc-mock:test', calls[-1])
        result, calls = self.launch(overrides='VM_BMC_GRACEFUL_RESTART_FORCE_AFTER="5m;x"\n')
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(any(c.startswith('run ') for c in calls))

    def test_invalid_configuration_does_not_start_container(self):
        result, calls = self.launch(overrides='BMC_INSTANCE_INDEX=invalid\n')
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(calls, [])

    def test_first_boot_authorizes_before_start_and_propagates_failure(self):
        for failure in (False, True):
            with tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                for name, code in [('authorize', 'echo authorize >>"$CALL_LOG"'),
                                   ('systemctl', 'echo "$*" >>"$CALL_LOG"; exit ' + ('1' if failure else '0'))]:
                    p=root/name;p.write_text('#!/bin/sh\n'+code+'\n');p.chmod(0o755)
                script=(ROOT/'first-boot.sh').read_text().replace('/usr/local/libexec/vm-library-authorize-key', str(root/'authorize'))
                result=subprocess.run(['sh','-c',script],env={**os.environ,'PATH':str(root)+':'+os.environ['PATH'],'CALL_LOG':str(root/'calls')})
                self.assertEqual(result.returncode, 1 if failure else 0)
                self.assertEqual((root/'calls').read_text().splitlines(),['authorize','start vm-bmc-mock.service'])

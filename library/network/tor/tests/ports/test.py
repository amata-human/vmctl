#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[2] / 'configure-port.sh'

class PortSetupTest(unittest.TestCase):
    def run_port(self, name='enp9s0', failure=False):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            net = root / 'net'
            net.mkdir()
            (net / name).mkdir()
            (net / name / 'address').write_text('52:54:00:01:02:03\n')
            (net / name / 'carrier').write_text('0\n')
            log = root / 'calls'
            ip = root / 'ip'
            ip.write_text('#!/bin/sh\nprintf "%s\\n" "$*" >> "$CALLS"\nexit ' + ('1' if failure else '0') + '\n')
            ip.chmod(0o755)
            result = subprocess.run(['sh', str(SCRIPT), 'swp32', '52:54:00:01:02:03', '9216'],
                                    env=dict(os.environ, PATH=f'{root}:{os.environ["PATH"]}',
                                             VM_TOR_SYS_CLASS_NET=str(net), CALLS=str(log)),
                                    text=True, capture_output=True)
            return result, log.read_text()

    def test_arbitrary_mac_name_and_disconnected_port(self):
        result, calls = self.run_port()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(calls, 'link set dev enp9s0 down\nlink set dev enp9s0 name swp32\nlink set dev swp32 mtu 9216 up\n')

    def test_repeated_setup_does_not_drop_link(self):
        result, calls = self.run_port('swp32')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(calls, 'link set dev swp32 mtu 9216 up\n')

    def test_link_failure_is_terminal(self):
        result, calls = self.run_port(failure=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(calls, 'link set dev enp9s0 down\n')

if __name__ == '__main__':
    unittest.main()

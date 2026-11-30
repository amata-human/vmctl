#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Stage only BMC source dependencies, with no host compiler or image builder."""
from pathlib import Path
import runpy
import shutil
import sys
import tempfile

BMC = Path(__file__).resolve().parent
ROOT = BMC.parents[1]


def stage(recipe):
    with tempfile.TemporaryDirectory(prefix='.source-', dir=recipe) as directory:
        inputs = Path(directory) / 'inputs'
        inputs.mkdir()
        for name in ('provision.sh', 'build-guest.sh',
                     'run-bmc-mock.sh', 'vm-bmc-mock.service', 'defaults.env', 'first-boot.sh'):
            shutil.copy2(BMC / name, inputs / name)
        mock = inputs / 'bmc-mock'
        mock.mkdir()
        for name in ('build.sh', 'image-reference.sh', 'source.env'):
            shutil.copy2(BMC / 'bmc-mock' / name, mock / name)
        for patch in (BMC / 'bmc-mock').glob('*.patch'):
            shutil.copy2(patch, mock / patch.name)
        stage_go = runpy.run_path(str(ROOT / 'scripts/stage-go-source.py'))['stage']
        stage_go(ROOT, inputs / 'go-source', ['library/bmc/shims/virsh/cmd/vm-bmc-virsh'])
        previous = recipe / 'inputs'
        if previous.exists():
            shutil.rmtree(previous)
        inputs.rename(previous)


if __name__ == '__main__':
    try:
        stage(Path(sys.argv[1]))
    except (OSError, ValueError, IndexError, shutil.Error) as error:
        print(f'cannot stage BMC source inputs: {error}', file=sys.stderr)
        sys.exit(1)

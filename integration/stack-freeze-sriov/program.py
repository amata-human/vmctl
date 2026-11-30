# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Run inside the Linux guest, through vm shell, to program/check the fixture."""
import mmap
import pathlib
import struct
import sys
import subprocess

root = pathlib.Path('/sys/bus/pci/devices')

def devices(identifier):
    return sorted(p for p in root.iterdir() if
                  (p / 'vendor').read_text().strip() == '0x1b36' and
                  (p / 'device').read_text().strip() == identifier)

pf, = devices('0x1010')
if sys.argv[1] == 'program':
    # Linux's generic PF stub calls pci_enable_sriov and discovers the VFs
    # even when their devfns lie beyond an ordinary PCIe downstream slot scan.
    subprocess.run(['modprobe', 'pci-pf-stub'], check=True)
    pathlib.Path('/sys/bus/pci/drivers/pci-pf-stub/new_id').write_text('1b36 1010')
    (pf / 'sriov_numvfs').write_text('2')

vfs = devices('0x1011')
assert len(vfs) == 2, f'expected two enabled VFs, got {len(vfs)}'
for number, p in enumerate([pf] + vfs, 1):
    if sys.argv[1] == 'program':
        # The driverless functions have no probe routine enabling BAR decode.
        with (p / 'config').open('r+b', buffering=0) as config:
            config.seek(4)
            command, = struct.unpack('<H', config.read(2))
            config.seek(4)
            config.write(struct.pack('<H', command | 2))
    with (p / 'resource0').open('r+b', buffering=0) as resource:
        with mmap.mmap(resource.fileno(), 4096) as registers:
            expected = number * 0x1111
            if sys.argv[1] == 'program':
                registers[:8] = struct.pack('<Q', expected)
            actual, = struct.unpack('<Q', registers[:8])
            assert actual == expected, f'{p.name}: got {actual:#x}, expected {expected:#x}'
print('PASS: enabled PF/VF topology and native registers')

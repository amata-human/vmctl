# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Program VPD once, then check restored readback without issuing another read."""
import mmap
import pathlib
import struct
import sys

root = pathlib.Path('/sys/bus/pci/devices')
p, = [p for p in root.iterdir() if
      (p / 'vendor').read_text().strip() == '0x1b36' and
      (p / 'device').read_text().strip() == '0x1010']
with (p / 'config').open('r+b', buffering=0) as config:
    if sys.argv[1] == 'program':
        config.seek(4)
        command, = struct.unpack('<H', config.read(2))
        config.seek(4)
        config.write(struct.pack('<H', command | 2))
    config.seek(0x34)
    capability = config.read(1)[0]
    visited = set()
    while capability:
        assert capability not in visited, 'cyclic PCI capability list'
        visited.add(capability)
        config.seek(capability)
        kind, following = config.read(2)
        if kind == 3:
            break
        capability = following
    assert capability, 'VPD capability missing'
    if sys.argv[1] == 'program':
        config.seek(capability + 2)
        config.write(struct.pack('<H', 4))
    config.seek(capability + 2)
    command, value = struct.unpack('<HI', config.read(6))
    assert command == 0x8004 and value == 0x51a70004, 'VPD readback state differs'
    config.seek(capability + 4)
    config.write(struct.pack('<I', 0xdeadbeef))
    config.seek(capability + 4)
    assert struct.unpack('<I', config.read(4))[0] == value, 'VPD data became writable'
with (p / 'resource0').open('r+b', buffering=0) as resource:
    with mmap.mmap(resource.fileno(), 4096) as registers:
        if sys.argv[1] == 'program':
            registers[:8] = struct.pack('<Q', 0x11223344)
        assert struct.unpack('<Q', registers[:8])[0] == 0x11223344, 'BAR state differs'
print('PASS: read-only VPD result, completion flag, and native register state')

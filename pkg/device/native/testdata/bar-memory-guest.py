#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Run as root in a disposable KVM guest with the bar-memory test device."""
import json
import mmap
import os
import pathlib
import ctypes
import time

matches = [p for p in pathlib.Path('/sys/bus/pci/devices').iterdir()
           if (p / 'vendor').read_text().strip() == '0x1234'
           and (p / 'device').read_text().strip() == '0x11f0']
if len(matches) != 1:
    raise RuntimeError(f'expected one BAR-memory fixture, found {len(matches)}')
with open(matches[0] / 'enable', 'w') as enable:
    enable.write('1')
fd = os.open(matches[0] / 'resource0', os.O_RDWR | os.O_SYNC)
try:
    with mmap.mmap(fd, 8192, mmap.MAP_SHARED, mmap.PROT_READ | mmap.PROT_WRITE) as bar:
        read = lambda offset: ctypes.c_uint32.from_buffer(bar, offset).value
        if read(0) != 42 or read(4096) not in (7, 0x12345678):
            raise RuntimeError('unexpected initial register values')
        ctypes.c_uint32.from_buffer(bar, 4096).value = 55
        if read(4096) != 56:
            raise RuntimeError('mapped write failed to invoke BAR-relative callback')
        ctypes.c_uint32.from_buffer(bar, 4100).value = 99
        if read(4100) != 0:
            raise RuntimeError('guest write changed read-only backing')
        results = {}
        count = 200000
        for label, offset, expected in [('callback', 0, 42), ('mapped', 4096, 56)]:
            start = time.perf_counter_ns()
            total = sum(read(offset) for _ in range(count))
            elapsed = time.perf_counter_ns() - start
            if total != count * expected:
                raise RuntimeError(f'{label} read lost register contents')
            results[label] = {'reads': count, 'ns_per_read': elapsed / count}
        results['speedup'] = results['callback']['ns_per_read'] / results['mapped']['ns_per_read']
        print(json.dumps(results, indent=2))
finally:
    os.close(fd)

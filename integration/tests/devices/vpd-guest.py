#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Verify Linux PCI VPD enumeration and data without a custom guest driver."""
import os
from pathlib import Path


def check(path):
    with (path / "config").open("rb", buffering=0) as config:
        data = config.read(256)
    capabilities = {}
    offset = data[0x34]
    seen = set()
    while offset:
        assert offset >= 0x40 and offset % 4 == 0 and offset not in seen
        seen.add(offset)
        capabilities[data[offset]] = offset
        offset = data[offset + 1]
    # PCIe, VPD, vendor capability and MSI-X must coexist.
    assert {0x10, 0x03, 0x09, 0x11} <= capabilities.keys(), capabilities
    assert data[capabilities[0x09] + 2] == 8

    with (path / "vpd").open("rb", buffering=0) as vpd:
        identity = vpd.read()
        assert len(identity) == 41, identity
        assert identity[:3] == b"\x82\x08\x00"
        assert identity[3:11] == b"VPD Test"
        assert identity[11:14] == b"\x90\x1a\x00"
        assert identity[14:25] == b"PN\x08PART0001"
        assert identity[25:36] == b"SN\x08SERIAL01"
        assert identity[36:39] == b"RV\x01"
        assert sum(identity[:40]) % 256 == 0
        assert identity[40] == 0x78
        # Exercise Linux's partial-dword and end-of-file reads.
        for offset, count in ((1, 1), (2, 7), (27, 9), (38, 8), (41, 4)):
            assert os.pread(vpd.fileno(), count, offset) == identity[offset:offset + count]

    # Issue a raw PCI VPD write: the read-only identity must be preserved and
    # the write completion flag must clear, so a guest cannot hang polling it.
    cap = capabilities[0x03]
    with (path / "config").open("r+b", buffering=0) as config:
        assert os.pwrite(config.fileno(), b"FAIL", cap + 4) == 4
        assert os.pwrite(config.fileno(), (0x8000 | 28).to_bytes(2, "little"), cap + 2) == 2
        assert int.from_bytes(os.pread(config.fileno(), 2, cap + 2), "little") == 28
    with (path / "vpd").open("rb", buffering=0) as vpd:
        assert vpd.read() == identity
    return identity


def main():
    devices = sorted(path for path in Path("/sys/bus/pci/devices").iterdir()
                     if (path / "vendor").read_text().strip() == "0x1234"
                     and (path / "device").read_text().strip() == "0x11f0")
    assert len(devices) == 2, devices
    identities = [check(path) for path in devices]
    assert identities[0] == identities[1]
    print("PCI_VPD_GUEST_PASSED attachments=2 serial=SERIAL01")


if __name__ == "__main__":
    main()

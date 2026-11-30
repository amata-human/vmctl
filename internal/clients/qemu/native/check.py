#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Compile frontend unit tests against a configured QEMU 11.1.0 release tree."""
import json
import pathlib
import shlex
import subprocess
import sys
import tempfile


def compilation_flags(commands, filename):
    entry = next(c for c in commands if c["file"].endswith("/" + filename))
    original = shlex.split(entry["command"])
    flags = []
    skip = False
    for arg in original:
        if skip:
            skip = False
            continue
        if arg in ("-o", "-MQ", "-MF"):
            skip = True
        elif arg not in ("-c", "-MD") and not arg.endswith("/" + filename):
            flags.append(arg)
    flags += ["-ffunction-sections", "-fdata-sections", "-Wno-unused-function", "-Werror"]
    return flags


def main():
    if len(sys.argv) != 2:
        raise ValueError("usage: check.py QEMU-11.1.0-SOURCE")
    source = pathlib.Path(sys.argv[1]).resolve()
    if (source / "VERSION").read_text().strip() != "11.1.0":
        raise ValueError("expected QEMU 11.1.0 release source")
    build = source / "build-vmctl"
    commands = json.loads((build / "compile_commands.json").read_text())
    flags = compilation_flags(commands, "vmctl-pci.c")
    libraries = shlex.split(subprocess.check_output(
        ["pkg-config", "--libs", "glib-2.0"], text=True))
    with tempfile.TemporaryDirectory(prefix="vmctl-frontend-tests-") as temporary:
        # Exercise QEMU's real FLR bit handling and reset dispatch. Discard
        # unrelated PCIe helper sections when linking these callback fixtures.
        pcie = str(pathlib.Path(temporary) / "pcie.o")
        subprocess.run(compilation_flags(commands, "pcie.c") +
                       ["-c", str(source / "hw/pci/pcie.c"), "-o", pcie],
                       cwd=build, check=True)
        for fixture in sorted((pathlib.Path(__file__).parent / "testdata").glob("*.c")):
            binary = str(pathlib.Path(temporary) / fixture.stem)
            subprocess.run(flags + [str(fixture.resolve()), pcie, "-Wl,--gc-sections", "-o", binary] + libraries,
                           cwd=build, check=True)
            subprocess.run([binary], check=True)
            print(f"PASS {fixture.name}", flush=True)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, StopIteration, subprocess.CalledProcessError) as error:
        print(f"native frontend test failed: {error}", file=sys.stderr)
        sys.exit(1)

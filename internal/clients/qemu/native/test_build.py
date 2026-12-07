#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Exercise the release build recipe without compiling or launching QEMU."""
import os
import pathlib
import shutil
import subprocess
import tempfile
import unittest


class ReleaseBuildTest(unittest.TestCase):
    def run_recipe(self, version):
        with tempfile.TemporaryDirectory(prefix="vmctl-release-test-") as temporary:
            root = pathlib.Path(temporary)
            source = root / "source"
            misc = source / "hw" / "misc"
            misc.mkdir(parents=True)
            (source / "VERSION").write_text(version + "\n")
            (misc / "meson.build").write_text("")
            configure = source / "configure"
            configure.write_text('#!/bin/sh\nprintf "%s\\n" "$@" > configure.args\n')
            configure.chmod(0o755)
            tools = root / "bin"
            tools.mkdir()
            for command in ("cat", "cp", "dirname", "mkdir", "realpath"):
                tools.joinpath(command).symlink_to(shutil.which(command))
            patch = tools / "patch"
            patch.write_text('#!/bin/sh\nprintf "%s\\n" "$@" > patch.args\ncat > patch.input\n')
            patch.chmod(0o755)
            ninja = tools / "ninja"
            ninja.write_text('#!/bin/sh\nprintf "%s\\n" "$*" >> ninja.args\n')
            ninja.chmod(0o755)
            recipe = pathlib.Path(__file__).with_name("build.sh")
            result = subprocess.run(
                ["/bin/bash", str(recipe), str(source), str(root / "install")],
                env=dict(os.environ, PATH=str(tools), VMCTL_QEMU_JOBS="2"),
                cwd=root, capture_output=True, text=True, check=False,
            )
            if version != "11.1.0":
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("expected QEMU 11.1.0 release source", result.stderr)
                self.assertFalse((source / "build-vmctl").exists())
                return
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual((root / "patch.args").read_text().splitlines(),
                             ["--batch", "--forward", "--fuzz=0", "-d", str(source), "-p1"])
            self.assertEqual((root / "patch.input").read_bytes(),
                             recipe.with_name("ast2600-i2c.patch").read_bytes())
            self.assertEqual((misc / "vmctl-pci.c").read_bytes(),
                             recipe.with_name("vmctl-pci.c").read_bytes())
            self.assertIn("files('vmctl-pci.c')", (misc / "meson.build").read_text())
            build = source / "build-vmctl"
            arguments = (build / "configure.args").read_text().splitlines()
            self.assertIn("--target-list=x86_64-softmmu,aarch64-softmmu", arguments)
            self.assertIn("--enable-usb-redir", arguments)
            self.assertIn("--disable-download", arguments)
            self.assertEqual((build / "ninja.args").read_text().splitlines(),
                             ["-j 2", "install"])

    def test_builds_both_emulators_with_native_frontend_on_11_1_0(self):
        self.run_recipe("11.1.0")

    def test_rejects_old_release_without_arm_nested_kvm(self):
        self.run_recipe("9.2.4")


if __name__ == "__main__":
    unittest.main()

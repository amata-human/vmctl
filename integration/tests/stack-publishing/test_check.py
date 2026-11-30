#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

"""Host-safe regression checks for the stack publishing acceptance fixture."""

import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


CHECK = Path(__file__).with_name("check.py")


class ManifestTests(unittest.TestCase):
    def render(self, path, architecture):
        subprocess.run(
            [sys.executable, str(CHECK), "render", str(path), "127.0.0.1:5000/team/node:v1", architecture],
            check=True,
            capture_output=True,
            text=True,
        )

    def test_arm_runtime_firmware_survives_source_free_deployment(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            producer, consumer = root / "producer", root / "consumer"
            producer.mkdir()
            consumer.mkdir()
            (producer / "images/node").mkdir(parents=True)
            (producer / "images/node/Image.pkr.hcl").write_text("build fixture")
            firmware = producer / "firmware/QEMU_EFI.fd"
            firmware.parent.mkdir()
            firmware.write_bytes(b"runtime firmware fixture")
            self.render(producer / "vm.yaml", "aarch64")

            # The consumer receives the unchanged manifest and runtime assets,
            # and remains deployable after producer build sources disappear.
            shutil.copyfile(producer / "vm.yaml", consumer / "vm.yaml")
            shutil.copytree(producer / "firmware", consumer / "firmware")
            shutil.rmtree(producer / "images")
            self.assertEqual((producer / "vm.yaml").read_bytes(), (consumer / "vm.yaml").read_bytes())
            self.assertFalse((consumer / "images").exists())
            content = (consumer / "vm.yaml").read_text()
            references = re.findall(r"^    firmware: (.+)$", content, re.MULTILINE)
            self.assertEqual(references, ["./firmware/QEMU_EFI.fd"] * 2)
            for reference in references:
                self.assertFalse(Path(reference).is_absolute())
                self.assertEqual((consumer / reference).read_bytes(), b"runtime firmware fixture")
                self.assertNotIn("images", Path(reference).parts)

    def test_amd64_has_no_arm_firmware_dependency(self):
        with tempfile.TemporaryDirectory() as temporary:
            path = Path(temporary) / "vm.yaml"
            self.render(path, "x86_64")
            self.assertNotIn("firmware:", path.read_text())


if __name__ == "__main__":
    unittest.main()

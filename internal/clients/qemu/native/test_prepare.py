#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Test download selection and checksum gates without building QEMU."""
import os
import pathlib
import shutil
import subprocess
import tempfile
import unittest


class PrepareTest(unittest.TestCase):
    def run_prepare(self, overrides, reject=""):
        with tempfile.TemporaryDirectory() as temporary:
            root = pathlib.Path(temporary)
            recipe = pathlib.Path(__file__).with_name("prepare.sh")
            shutil.copy(recipe, root / "prepare.sh")
            (root / "build.sh").write_text('echo built > "$TEST_ROOT/built"\n')
            tools = root / "bin"
            tools.mkdir()
            for name in ("realpath", "dirname", "mktemp", "rm", "bash"):
                tools.joinpath(name).symlink_to(shutil.which(name))
            scripts = {
                "curl": """#!/bin/bash
printf '%s\\n' "${@: -1}" >> "$TEST_ROOT/urls"
""",
                "tar": """#!/bin/bash
mkdir -p "${@: -1}/qemu-11.1.0/python/wheels"
""",
                "sha256sum": """#!/bin/bash
read -r digest path
printf '%s\\n' "$digest" >> "$TEST_ROOT/hashes"
[[ "$path" != *"$REJECT"* || -z "$REJECT" ]]
""",
            }
            # tar's stub needs mkdir, but no real downloader or extractor is available.
            tools.joinpath("mkdir").symlink_to(shutil.which("mkdir"))
            for name, contents in scripts.items():
                path = tools / name
                path.write_text(contents)
                path.chmod(0o755)
            env = dict(os.environ, PATH=str(tools), TEST_ROOT=str(root), REJECT=reject)
            result = subprocess.run(
                ["/bin/bash", str(root / "prepare.sh"), str(root / "install"),
                 overrides.get("source-url", ""),
                 overrides.get("qmp-wheel-url", ""),
                 overrides.get("source-sha256", ""),
                 overrides.get("qmp-wheel-sha256", "")],
                env=env, capture_output=True, text=True, check=False,
            )
            urls = (root / "urls").read_text().splitlines()
            hashes = (root / "hashes").read_text().splitlines()
            return result, urls, hashes, (root / "built").exists()

    def test_default_and_override_urls_keep_pinned_hashes(self):
        defaults = [
            "https://download.qemu.org/qemu-11.1.0.tar.xz",
            "https://files.pythonhosted.org/packages/47/8e/0d41329b82879ee1d4b522566c6d06368119650f8143168f3c3edf2a8afe/qemu_qmp-0.0.6-py3-none-any.whl",
        ]
        names = ("source-url", "qmp-wheel-url")
        for overrides, expected in [
            ({}, defaults),
            (dict.fromkeys(names, ""), defaults),
            ({names[0]: "https://mirror.example/qemu.tar.xz"},
             ["https://mirror.example/qemu.tar.xz", defaults[1]]),
            ({names[1]: "https://mirror.example/qmp.whl"},
             [defaults[0], "https://mirror.example/qmp.whl"]),
            (dict(zip(names, ["file:///cache/qemu.tar.xz", "file:///cache/qmp.whl"])),
             ["file:///cache/qemu.tar.xz", "file:///cache/qmp.whl"]),
        ]:
            with self.subTest(overrides=overrides):
                result, urls, hashes, built = self.run_prepare(overrides)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(urls, expected)
                self.assertEqual(hashes, [
                    "6ee1d1a61f68212476b27108c26da5f449dc09b626d42f8279ba0dc2e08fa858",
                    "5d7c5af0e9de427696e3bf72e333965c3a697929f77f6b7ddc30c989fc7b539b",
                ])
                self.assertTrue(built)

    def test_configured_checksums_are_used(self):
        result, _, hashes, built = self.run_prepare({
            "source-sha256": "a" * 64,
            "qmp-wheel-sha256": "b" * 64,
        })
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(hashes, ["a" * 64, "b" * 64])
        self.assertTrue(built)

    def test_checksum_failure_prevents_build(self):
        for rejected, downloads in [("qemu.tar.xz", 1), (".whl", 2)]:
            with self.subTest(rejected=rejected):
                result, urls, _, built = self.run_prepare({
                    "source-url": "https://mirror.example/source",
                    "qmp-wheel-url": "https://mirror.example/wheel",
                }, rejected)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(len(urls), downloads)
                self.assertFalse(built)


if __name__ == "__main__":
    unittest.main()

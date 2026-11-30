# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Verify the recipe input closure, without compiling or building images."""
import hashlib
import importlib.util
from pathlib import Path
import re
import shutil
import tempfile
import unittest

BMC = Path(__file__).resolve().parents[2]
REPO = BMC.parents[1]
spec = importlib.util.spec_from_file_location('stage_bmc', BMC / 'stage-source.py')
STAGE = importlib.util.module_from_spec(spec)
spec.loader.exec_module(STAGE)


def digest(directory):
    result = hashlib.sha256()
    for path in sorted(directory.rglob('*')):
        if path.is_file():
            result.update(str(path.relative_to(directory)).encode())
            result.update(path.read_bytes())
    return result.hexdigest()


class SourceInputs(unittest.TestCase):
    def test_sources_and_dependencies_are_stable_cache_inputs(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / 'repo'
            source.mkdir()
            for name in ('go.mod', 'go.sum'):
                shutil.copy2(REPO / name, source / name)
            (source / 'scripts').mkdir()
            for name in ('stage-go-source.py', 'image-build-go.sh'):
                shutil.copy2(REPO / 'scripts' / name, source / 'scripts' / name)
            for package in ('library/bmc/shims/virsh', 'internal/vsock', 'internal/diagnostic'):
                shutil.copytree(REPO / package, source / package)
            recipe = root / 'recipe'
            recipe.mkdir()
            original = STAGE.ROOT
            try:
                STAGE.ROOT = source
                STAGE.stage(recipe)
                first = digest(recipe / 'inputs')
                self.assertTrue((recipe / 'inputs/go-source/internal/vsock/vsock_linux.go').is_file())
                self.assertFalse(list((recipe / 'inputs').rglob('*_test.go')))
                self.assertFalse(list((recipe / 'inputs').rglob('*.tar')))
                STAGE.stage(recipe)
                self.assertEqual(first, digest(recipe / 'inputs'))
                dependency = source / 'internal/diagnostic/error.go'
                dependency.write_text(dependency.read_text() + '\n// changed dependency\n')
                STAGE.stage(recipe)
                self.assertNotEqual(first, digest(recipe / 'inputs'))
            finally:
                STAGE.ROOT = original

    def test_both_recipes_consume_only_local_inputs(self):
        for recipe in (BMC / 'build', BMC / 'arm64/build'):
            with self.subTest(recipe=recipe), tempfile.TemporaryDirectory() as directory:
                staged = Path(directory)
                STAGE.stage(staged)
                text = (recipe / 'Image.pkr.hcl').read_text()
                # Only provisioners consume host source files; plugin names are not paths.
                build = text[text.index('build {'):]
                for name in re.findall(r'^\s*(?:source|script)\s*=\s*"([^"]+)"', build, re.M):
                    path = Path(name)
                    self.assertFalse(path.is_absolute())
                    self.assertNotIn('..', path.parts)
                    self.assertTrue((staged / path).exists(), name)

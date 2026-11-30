#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Stage a Go module's selected packages and local imports, without compiling."""
import argparse
from pathlib import Path
import re
import shutil
import tempfile


def stage(root, destination, packages):
    root = root.resolve()
    module_text = (root / 'go.mod').read_text()
    module = re.search(r'^module\s+(\S+)', module_text, re.M).group(1)
    toolchain = re.search(r'^toolchain\s+(go\S+)', module_text, re.M)
    release = re.search(r'^go\s+(\d+\.\d+\.\d+)\s*$', module_text, re.M)
    if toolchain:
        pinned = toolchain.group(1)
    elif release:
        # Go omits a redundant toolchain directive when it equals the minimum.
        pinned = 'go' + release.group(1)
    else:
        raise ValueError(f'missing pinned Go toolchain in {root / "go.mod"}')
    destination.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix='.go-source-', dir=destination.parent) as temporary:
        staged = Path(temporary) / 'source'
        staged.mkdir()
        for name in ('go.mod', 'go.sum'):
            if (root / name).is_file():
                shutil.copy2(root / name, staged / name)
        shutil.copy2(Path(__file__).with_name('image-build-go.sh'), staged / 'image-build-go.sh')
        (staged / 'go-toolchain').write_text(pinned + '\n')
        pending = list(packages)
        visited = set()
        while pending:
            package = Path(pending.pop())
            source = (root / package).resolve()
            if not source.is_relative_to(root) or not source.is_dir():
                raise ValueError(f'expected package directory beneath module root: {package}')
            package = source.relative_to(root)
            if package in visited:
                continue
            visited.add(package)
            # Preserve nested module boundaries and relative replace directives.
            for ancestor in (source, *source.parents):
                if not ancestor.is_relative_to(root):
                    break
                for name in ('go.mod', 'go.sum'):
                    manifest = ancestor / name
                    if manifest.is_file():
                        output = staged / manifest.relative_to(root)
                        output.parent.mkdir(parents=True, exist_ok=True)
                        shutil.copy2(manifest, output)
                if ancestor == root:
                    break
            target = staged / package
            target.mkdir(parents=True, exist_ok=True)
            files = [p for p in source.iterdir() if p.is_file() and
                     p.suffix in ('.go', '.c', '.h', '.s', '.S', '.syso') and
                     not p.name.endswith('_test.go')]
            if not any(p.suffix == '.go' for p in files):
                raise ValueError(f'no Go source in package: {package}')
            for file in files:
                shutil.copy2(file, target / file.name)
                if file.suffix != '.go':
                    continue
                text = file.read_text()
                imports = re.findall(r'^import\s+\((.*?)\)', text, re.M | re.S)
                imports += re.findall(r'^import\s+([^\n]+)', text, re.M)
                for block in imports:
                    for imported in re.findall(r'"([^"\n]+)"', block):
                        if imported.startswith(module + '/'):
                            pending.append(imported[len(module) + 1:])
                for declaration in re.findall(r'^//go:embed\s+(.+)$', text, re.M):
                    for pattern in declaration.split():
                        matches = list(source.glob(pattern.removeprefix('all:')))
                        if not matches:
                            raise ValueError(f'embedded input not found: {package}/{pattern}')
                        for asset in matches:
                            if not asset.resolve().is_relative_to(source):
                                raise ValueError(f'embedded input escapes package: {asset}')
                            dest = target / asset.relative_to(source)
                            dest.parent.mkdir(parents=True, exist_ok=True)
                            if asset.is_dir():
                                shutil.copytree(asset, dest, dirs_exist_ok=True)
                            else:
                                shutil.copy2(asset, dest)
        if destination.exists():
            shutil.rmtree(destination)
        staged.rename(destination)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--root', type=Path, default=Path(__file__).resolve().parents[1])
    parser.add_argument('destination', type=Path)
    parser.add_argument('packages', nargs='+')
    args = parser.parse_args()
    try:
        stage(args.root, args.destination, args.packages)
    except (OSError, ValueError, shutil.Error) as error:
        parser.exit(1, f'cannot stage Go source: {error}\n')

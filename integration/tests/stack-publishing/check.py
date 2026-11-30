#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

"""Render the acceptance manifest and check public CLI output."""

import argparse
import json
import re
import sys
from pathlib import Path


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    render = commands.add_parser("render")
    render.add_argument("path", type=Path)
    render.add_argument("reference")
    render.add_argument("arch", choices=["x86_64", "aarch64"])
    recipe = commands.add_parser("recipe")
    recipe.add_argument("path", type=Path)
    recipe.add_argument("arch", choices=["x86_64", "aarch64"])
    replacement = commands.add_parser("replacement-recipe")
    replacement.add_argument("path", type=Path)
    remote = commands.add_parser("remote")
    remote.add_argument("path", type=Path)
    remote.add_argument("expected_hash")
    history = commands.add_parser("history")
    history.add_argument("path", type=Path)
    history.add_argument("reference")
    history.add_argument("original_hash")
    history.add_argument("replacement_hash")
    failure = commands.add_parser("failure")
    failure.add_argument("path", type=Path)
    failure.add_argument("expected", nargs="+")
    machines = commands.add_parser("machines")
    machines.add_argument("directory", type=Path)
    machines.add_argument("expected_hash")
    machines.add_argument("reference")
    machines.add_argument("--previous", type=Path)
    count = commands.add_parser("requests")
    count.add_argument("log", type=Path)
    count.add_argument("path")
    args = parser.parse_args()

    if args.command == "recipe":
        # Reserved metadata is literal in the final, cached build context.
        content, count = re.subn(
            r'^  vm_arch\s*= "x86_64"$',
            "  vm_arch       = " + json.dumps(args.arch),
            args.path.read_text(),
            flags=re.MULTILINE,
        )
        if count != 1:
            raise ValueError("expected one architecture metadata field in the recipe")
        args.path.write_text(content)
    elif args.command == "replacement-recipe":
        content = args.path.read_text()
        original = "stack publishing acceptance"
        if content.count(original) != 1:
            raise ValueError("expected one guest marker in the recipe")
        args.path.write_text(content.replace(original, "stack publishing replacement"))
    elif args.command == "remote":
        metadata = json.loads(args.path.read_text())
        if metadata.get("vm_hash") != args.expected_hash:
            raise ValueError(f"remote tag selected an unexpected image: {metadata.get('vm_hash')}")
    elif args.command == "history":
        versions = []
        for line in args.path.read_text().splitlines()[1:]:
            columns = line.split()
            if len(columns) < 3:
                raise ValueError(f"invalid image list row: {line!r}")
            if columns[1] == args.reference:
                versions.append((columns[0], int(columns[2]), columns[-1] == "yes"))
        if len(versions) != 2:
            raise ValueError(f"expected two retained local image versions, got {versions}")
        for digest, version, current in versions:
            expected_hash = {1: args.original_hash, 2: args.replacement_hash}.get(version)
            if (
                expected_hash is None
                or not expected_hash.removeprefix("sha256:").startswith(digest)
                or current != (version == 2)
            ):
                raise ValueError(f"unexpected retained image version: {(digest, version, current)}")
        if {version for _, version, _ in versions} != {1, 2}:
            raise ValueError(f"replacement did not retain both local versions: {versions}")
    elif args.command == "failure":
        message = args.path.read_text()
        for expected in args.expected:
            if expected not in message:
                raise ValueError(f"expected diagnostic {expected!r}, got {message!r}")
    elif args.command == "render":
        # JSON-quoted scalars are valid YAML and avoid shell substitution.
        config = 'version: "0.7"\nname: stack-publishing\nvms:\n'
        firmware = "    firmware: ./firmware/QEMU_EFI.fd\n" if args.arch == "aarch64" else ""
        for name in ("controller", "worker"):
            config += f"""  {name}:
    arch: {args.arch}
{firmware}    accelerator: kvm
    cpu_model: host
    cpus: 1
    memory_mib: 1024
    nics: []
    wait_ready: true
    image:
      tag: {json.dumps(args.reference)}
      build:
        path: ./images/node
        args:
          test_arch: {json.dumps(args.arch)}
"""
        args.path.write_text(config)
    elif args.command == "requests":
        suffix = " GET " + args.path
        print(sum(line.rstrip().endswith(suffix) for line in args.log.read_text().splitlines()))
    else:
        identities = []
        for name in ("controller", "worker"):
            machine = json.loads((args.directory / f"{name}.json").read_text())
            expected = {
                "name": name,
                "image": args.reference,
                "image_hash": args.expected_hash,
                "state": "running",
            }
            for key, value in expected.items():
                if machine.get(key) != value:
                    raise ValueError(f"{name}: expected {key}={value!r}, got {machine.get(key)!r}")
            if machine.get("runtime", {}).get("accelerator") != "kvm":
                raise ValueError(f"{name}: expected a KVM runtime")
            identities.append(machine["id"])
            if args.previous:
                previous = json.loads((args.previous / f"{name}.json").read_text())
                for key in ("id", "disk_path", "created_at"):
                    if machine.get(key) != previous.get(key):
                        raise ValueError(f"{name}: repeated up changed {key}")
                if machine["runtime"]["generation"] != previous["runtime"]["generation"]:
                    raise ValueError(f"{name}: repeated up restarted the VM")
        if len(set(identities)) != 2:
            raise ValueError("the two VM entries resolved to the same machine")


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError) as error:
        print(f"stack-publishing: {error}", file=sys.stderr)
        sys.exit(1)
